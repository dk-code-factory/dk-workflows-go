package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/jsonunicode"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const maxFrame = 3 << 20

func socketDirectory(path string, create bool) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("canonical absolute socket path required")
	}
	dir := filepath.Dir(path)
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	actual, err := filepath.EvalSymlinks(dir)
	if err != nil || actual != dir {
		return errors.New("canonical socket directory required")
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("socket directory must be private and owned by this user")
	}
	return nil
}
func readFrame(conn io.Reader) (value.Map, error) {
	r := bufio.NewScanner(conn)
	r.Buffer(make([]byte, 4096), maxFrame)
	if !r.Scan() {
		return nil, errors.Join(r.Err(), errors.New("missing service response or request"))
	}
	if err := jsonunicode.Validate(r.Bytes()); err != nil {
		return nil, err
	}
	return value.Object(r.Bytes())
}

func Call(ctx context.Context, path, action string, args value.Map) (value.Map, error) {
	if err := socketDirectory(path, false); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("private service socket unavailable")
	}
	conn, err := new(net.Dialer).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	timeout := 35 * time.Second
	if action == "release" {
		timeout = 10*time.Minute + 5*time.Second
	}
	if err = conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return nil, err
	}
	if err = json.NewEncoder(conn).Encode(value.Map{"action": action, "args": args}); err != nil {
		return nil, err
	}
	response, err := readFrame(conn)
	if err != nil {
		return nil, err
	}
	if text := value.String(response["error"]); text != "" {
		return nil, errors.New(text)
	}
	result := value.Obj(response["result"])
	if result == nil {
		return nil, errors.New("invalid service response")
	}
	return result, nil
}

func (s *Server) serveOne(parent context.Context, conn net.Conn) {
	defer conn.Close()
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	reader := bufio.NewReader(io.LimitReader(conn, maxFrame+1))
	if first, err := reader.Peek(1); err == nil && first[0] == 'G' {
		s.metrics(ctx, reader, conn)
		return
	}
	m, err := readFrame(reader)
	var reply value.Map
	if err == nil {
		if len(m) != 2 || value.Obj(m["args"]) == nil {
			err = errors.New("invalid service request")
		} else {
			if m["action"] == "release" {
				stop()
				extended, end := context.WithTimeout(parent, 10*time.Minute)
				defer end()
				closeOnTimeout := context.AfterFunc(extended, func() { conn.Close() })
				defer closeOnTimeout()
				ctx = extended
			}
			reply, err = s.Handle(ctx, value.String(m["action"]), value.Obj(m["args"]))
		}
	}
	if err != nil {
		_ = json.NewEncoder(conn).Encode(value.Map{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(conn).Encode(value.Map{"result": reply})
}

func (s *Server) Serve(parent context.Context, path string) error {
	if s.Queue == nil || s.Runner == nil {
		return errors.New("service queue and workflow runner required")
	}
	if err := s.Policy.Validate(); err != nil {
		return err
	}
	if err := socketDirectory(path, true); err != nil {
		return err
	}
	root, err := s.Locations.Path("tasks")
	if err != nil {
		return err
	}
	release, err := storage.TryLock(filepath.Join(root, "service", "daemon.lock"))
	if err != nil {
		return err
	}
	defer release()
	socketLock, err := storage.TryLock(path + ".lock")
	if err != nil {
		return err
	}
	defer socketLock()
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("refusing to replace a non-socket")
		}
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			conn.Close()
			return errors.New("socket already in use")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	if err := s.Queue.Recover(parent); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	result := make(chan error, 1)
	go func() { result <- s.dispatch(ctx); cancel() }()
	var clients sync.WaitGroup
	slots := make(chan struct{}, 32)
	var failure error
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() == nil {
				failure = err
			}
			break
		}
		select {
		case slots <- struct{}{}:
			clients.Go(func() { defer func() { <-slots }(); s.serveOne(ctx, conn) })
		default:
			conn.Close()
		}
	}
	cancel()
	clients.Wait()
	return errors.Join(failure, <-result)
}
