package config

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func schemaBenchmarkInputs(b *testing.B) (value.Map, value.Map, value.Map) {
	b.Helper()
	ci, err := Defaults("dk-workflows:dk-ci")
	if err != nil {
		b.Fatal(err)
	}
	fix, err := Defaults("dk-workflows:dk-pr-fix")
	if err != nil {
		b.Fatal(err)
	}
	invocation := value.Map{"skill": "dk-workflows:dk-pr-fix", "options": fix, "required": true}
	scope := value.Map{"schema_version": 1, "skill_defaults": value.Map{
		"dk-workflows:dk-ci":     value.Map{"options": ci},
		"dk-workflows:dk-pr-fix": value.Map{"options": fix},
	}}
	return ci, invocation, scope
}

func BenchmarkSchemaValidation(b *testing.B) {
	ci, invocation, scope := schemaBenchmarkInputs(b)
	const invocationPath = "schemas/invocation.schema.json"
	const configPath = "schemas/config.schema.json"
	const optionsPath = "codex/skills/dk-ci/config.schema.json"
	inputs := []struct {
		name, path string
		input      value.Map
	}{
		{"InvocationHit", invocationPath, invocation},
		{"ConfigHit", configPath, scope},
		{"OptionsHit", optionsPath, ci},
		{"OversizedValid", configPath, value.Map{"extensions": value.Map{"note": strings.Repeat("x", 32<<10)}}},
	}
	for _, input := range inputs {
		b.Run(input.name, func(b *testing.B) {
			if err := ValidateSchema(input.path, input.input); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := ValidateSchema(input.path, input.input); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
	b.Run("AlternatingSchemas", func(b *testing.B) {
		for _, input := range inputs[:2] {
			if err := ValidateSchema(input.path, input.input); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			input := inputs[i%2]
			if err := ValidateSchema(input.path, input.input); err != nil {
				b.Fatal(err)
			}
		}
	})
	// More distinct valid inputs than the bounded cache can retain. Traversing
	// them in order exercises successful misses without timing input generation.
	unique := make([]value.Map, 1024)
	for i := range unique {
		unique[i] = value.Map{"skill": "dk-workflows:dk-ci", "options": ci, "instructions": fmt.Sprintf("Inspect current checks for request %d.", i)}
	}
	b.Run("UniqueValidMiss", func(b *testing.B) {
		for _, input := range unique {
			if err := ValidateSchema(invocationPath, input); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if err := ValidateSchema(invocationPath, unique[i%len(unique)]); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("InvalidCurrentOptions", func(b *testing.B) {
		invalid := value.Clone(ci).(value.Map)
		invalid["timeout_seconds"] = "invalid"
		if err := ValidateSchema(optionsPath, invalid); err == nil {
			b.Fatal("invalid option accepted")
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if err := ValidateSchema(optionsPath, invalid); err == nil {
				b.Fatal("invalid option accepted")
			}
		}
	})
	b.Run("ConcurrentHit", func(b *testing.B) {
		if err := ValidateSchema(invocationPath, invocation); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if err := ValidateSchema(invocationPath, invocation); err != nil {
					b.Error(err)
				}
			}
		})
	})
	b.Run("ConcurrentMixed", func(b *testing.B) {
		var next atomic.Uint64
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				input := unique[next.Add(1)%uint64(len(unique))]
				if err := ValidateSchema(invocationPath, input); err != nil {
					b.Error(err)
				}
			}
		})
	})
}

func BenchmarkSchemaAPI(b *testing.B) {
	ci, invocation, scope := schemaBenchmarkInputs(b)
	b.Run("ParseInvocation", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := ParseInvocation(invocation); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("ValidateOptions", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := ValidateOptions("dk-workflows:dk-ci", ci); err != nil {
				b.Fatal(err)
			}
		}
	})
	root := b.TempDir()
	l := Loader{Locations: storage.Locations{Home: root, Env: func(s string) string { return filepath.Join(root, s) }}}
	for _, repository := range []string{"", "github.com/upstream/repo", "github.com/owner/repo"} {
		path, err := l.ScopePath(repository)
		if err != nil {
			b.Fatal(err)
		}
		if err = storage.Write(path, scope); err != nil {
			b.Fatal(err)
		}
	}
	b.Run("ReadScope", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, _, err := l.ReadScope("github.com/owner/repo"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Effective", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := l.Effective("dk-workflows:dk-pr-fix", "github.com/owner/repo", "github.com/upstream/repo", nil); err != nil {
				b.Fatal(err)
			}
		}
	})
}
