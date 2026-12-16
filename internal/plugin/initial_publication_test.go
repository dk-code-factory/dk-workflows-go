package plugin

import (
	"encoding/json"
	"testing"
)

func TestInitialPublicationAuthorityRequiresExactOriginalShape(t *testing.T) {
	for _, raw := range []string{
		`null`, `{}`, `{"version":2,"base":"main","title":"Fix","body":""}`,
		`{"version":1,"base":"main","title":"Fix"}`,
		`{"version":1,"base":"main","title":"Fix","body":null}`,
		`{"version":1,"base":"main","title":"Fix","body":"","ready":true}`,
		`{"version":1,"base":"main:other","title":"Fix","body":""}`,
	} {
		var p InitialPublication
		if err := json.Unmarshal([]byte(raw), &p); err == nil {
			t.Fatal("accepted malformed or expanded authority", raw)
		}
	}
	var p InitialPublication
	if err := json.Unmarshal([]byte(`{"version":1,"base":"main","title":"Fix","body":""}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.Version != 1 || p.Base != "main" || p.Title != "Fix" || p.Body != "" {
		t.Fatal(p)
	}
}
