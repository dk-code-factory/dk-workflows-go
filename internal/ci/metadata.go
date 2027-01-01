package ci

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ReadMetadata serializes the initial identity read before a head window
// exists. Numeric and URL requests share one canonical repository/PR key.
func ReadMetadata(loc storage.Locations, checkout, repository, pr string, retry bool, read func() (github.LifecyclePin, error)) (github.LifecyclePin, error) {
	var empty github.LifecyclePin
	subject, err := tasks.Identity(repository, pr)
	if err != nil {
		return empty, err
	}
	root, err := loc.Path("ci")
	if err != nil {
		return empty, err
	}
	path := filepath.Join(root, "aliases", "local", value.MustDigest(subject)+".json")
	if checkout != "" {
		if err := storage.OutsideCheckout(path, checkout); err != nil {
			return empty, err
		}
	}
	unlock, err := storage.TryLock(path + ".observer.lock")
	if err != nil {
		return empty, err
	}
	defer unlock()
	state, err := storage.Read(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return empty, err
	}
	if state != nil && !value.Equal(state["subject"], subject) {
		return empty, errors.New("CI metadata subject changed")
	}
	if state["permission_denied"] != nil && !retry {
		return empty, errors.New("CI metadata access was denied, repair access and explicitly retry")
	}
	pin, err := read()
	if errors.Is(err, github.ErrAccessDenied) || errors.Is(err, os.ErrPermission) {
		return empty, errors.Join(err, storage.Write(path, value.Map{"subject": subject, "permission_denied": value.Map{"at": time.Now().Unix(), "reason": "GitHub metadata access denied"}}))
	}
	if err != nil {
		return empty, err
	}
	resolved, err := tasks.Identity(repository, pin.Pull.URL)
	if err != nil || !value.Equal(resolved, subject) {
		return empty, errors.New("CI metadata resolved to a different PR")
	}
	if state["permission_denied"] != nil {
		if err := storage.Write(path, value.Map{"subject": subject}); err != nil {
			return empty, err
		}
	}
	return pin, nil
}
