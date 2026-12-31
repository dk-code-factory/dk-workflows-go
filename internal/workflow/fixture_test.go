package workflow

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
)

func TestDependencyAccess(t *testing.T) {
	t.Parallel()
	source := servicepolicy.Source{Path: t.TempDir() + "/policy"}
	for _, registry := range []string{"https://proxy.golang.org", "files", "proxy.golang.org.evil", "file:///tmp"} {
		if err := os.WriteFile(source.Path, []byte(`{"version":1,"repositories":{"o/r":{"profile":"developer","validation":{"cache_registry":"`+registry+`"}}}}`), 0600); err != nil {
			t.Fatal(err)
		}
		if source.Validate() == nil {
			t.Fatal(registry)
		}
	}
	ctx, _ := isolatedFixture(t, "isolated", isolationFixtureImage, `,"cache_registry":"proxy.golang.org","scylla":true`)
	for _, recipe := range []string{"go-suite", "go-build"} {
		tool, err := projectCommandIdentity(ctx, projectCommand{recipe: recipe})
		if err != nil || tool["cache_registry"] != "proxy.golang.org" || (recipe == "go-suite") != (tool["fixture"] == scyllaImage) {
			t.Fatal(tool, err)
		}
	}
	args := containerArgs("fixture", isolationFixtureImage, "go", nil, "proxy.golang.org", "db", false, "")
	if !slices.Contains(args, "--network=container:db") || !slices.Contains(args, "GOPROXY=file:///work/dependencies") || slices.Contains(args, "--network=none") {
		t.Fatal(args)
	}
}

func TestScyllaIsolation(t *testing.T) {
	t.Parallel()
	if os.Getenv("DK_TEST_SCYLLA") != "1" {
		t.Skip("requires pinned toolchain and ScyllaDB images")
	}
	ctx, dir := isolatedFixture(t, "isolated", isolationFixtureImage, `,"scylla":true`)
	for name, body := range map[string]string{
		"go.mod": "module example.org/fixture\n\ngo 1.24\n",
		"check_test.go": `package fixture
import ("os";"testing";"io";"net/http";"strings")
func TestFixture(t *testing.T){
 endpoint:=os.Getenv("ALTERNATOR_ENDPOINT")
 if endpoint!="http://127.0.0.1:8000"{t.Fatal(endpoint)}
 req,err:=http.NewRequest("POST",endpoint,strings.NewReader("{}"))
 if err!=nil{t.Fatal(err)}
 req.Header.Set("X-Amz-Target","DynamoDB_20120810.ListTables")
 req.Header.Set("Content-Type","application/x-amz-json-1.0")
 res,err:=http.DefaultClient.Do(req)
 if err!=nil{t.Fatal(err)}
 defer res.Body.Close()
 body,err:=io.ReadAll(res.Body)
 if err!=nil||res.StatusCode!=200||!strings.Contains(string(body),"TableNames"){t.Fatal(res.Status,string(body),err)}
}
`} {
		if err := os.WriteFile(dir+"/"+name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	var stderr bytes.Buffer
	recipe := projectCommand{recipe: "go-suite"}
	_, err := runProjectProcess(ctx, dir, recipe, nil, nil, &out, &stderr)
	if err != nil || !strings.Contains(out.String(), `"Action":"pass"`) {
		t.Fatal(err, out.String(), stderr.String())
	}
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err = runProjectProcess(call, dir, recipe, nil, nil, io.Discard, io.Discard)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	listing, err := exec.CommandContext(ctx, "/usr/bin/docker", "ps", "-a", "--filter", "name=dkw-scylla-", "--format", "{{.Names}}").Output()
	if err != nil || len(listing) != 0 {
		t.Fatal(string(listing), err)
	}
}
