package config

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSchemaValidationUsesCurrentValues(t *testing.T) {
	t.Parallel()
	const path = "codex/skills/dk-ci/config.schema.json"
	for _, initiallyValid := range []bool{true, false} {
		options := value.Map{"timeout_seconds": 600}
		for step := 0; step < 4; step++ {
			valid := (step%2 == 0) == initiallyValid
			if valid {
				options["timeout_seconds"] = 600
			} else {
				options["timeout_seconds"] = "invalid"
			}
			err := ValidateSchema(path, options)
			if valid && err != nil {
				t.Fatal(err)
			}
			if !valid && (err == nil || !strings.Contains(err.Error(), "configuration fails "+path)) {
				t.Fatalf("current invalid option accepted or lost error context: %v", err)
			}
		}
	}
	options := value.Map{"timeout_seconds": 600}
	if err := ValidateSchema(path, options); err != nil {
		t.Fatal(err)
	}
	options["timeout_seconds"] = math.Inf(1)
	if err := ValidateSchema(path, options); err == nil {
		t.Fatal("canonicalization error hidden by prior success")
	}
	options["timeout_seconds"] = make(chan int)
	if err := ValidateSchema(path, options); err == nil {
		t.Fatal("unsupported current value accepted")
	}
}

func TestSchemaValidationSeparatesSchemasAndPreservesErrors(t *testing.T) {
	t.Parallel()
	for _, paths := range [][]string{
		{"schemas/config.schema.json", "schemas/invocation.schema.json"},
		{"schemas/invocation.schema.json", "schemas/config.schema.json"},
	} {
		for _, path := range paths {
			err := ValidateSchema(path, value.Map{})
			if (path == "schemas/config.schema.json") != (err == nil) {
				t.Fatalf("schema identity lost for %s: %v", path, err)
			}
		}
	}
	const missing = "schemas/missing-cache-test.schema.json"
	first := ValidateSchema(missing, value.Map{})
	second := ValidateSchema(missing, math.Inf(1))
	if first == nil || second == nil || first.Error() != second.Error() {
		t.Fatalf("schema loading must precede canonicalization: %v / %v", first, second)
	}
	typed := struct {
		Timeout int `json:"timeout_seconds"`
	}{600}
	const optionsPath = "codex/skills/dk-ci/config.schema.json"
	if err := ValidateSchema(optionsPath, typed); err != nil {
		t.Fatal("typed JSON normalization changed", err)
	}
	if err := ValidateSchema(optionsPath, value.Map{"timeout_seconds": 600}); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaValidationCacheBoundedFIFO(t *testing.T) {
	t.Parallel()
	var cache schemaValidationCache
	keys := make([]schemaValidationKey, schemaValidationCacheEntries+1)
	for i := range keys {
		keys[i] = schemaValidationKey{path: "schema", canonical: fmt.Sprint(i)}
	}
	for _, key := range keys[:schemaValidationCacheEntries] {
		cache.remember(key)
	}
	// Neither a hit nor a duplicate success changes FIFO insertion order.
	if !cache.contains(keys[0]) {
		t.Fatal("initial entry missing")
	}
	cache.remember(keys[0])
	cache.remember(keys[schemaValidationCacheEntries])
	if cache.contains(keys[0]) || !cache.contains(keys[1]) || !cache.contains(keys[schemaValidationCacheEntries]) {
		t.Fatal("oldest insertion was not evicted")
	}
	if len(cache.entries) != schemaValidationCacheEntries {
		t.Fatalf("cache has %d entries", len(cache.entries))
	}
	for i := 0; i < 2*schemaValidationCacheEntries; i++ {
		cache.remember(schemaValidationKey{path: "schema", canonical: fmt.Sprint(10000 + i)})
		if len(cache.entries) != schemaValidationCacheEntries {
			t.Fatal("cache exceeded entry limit")
		}
	}
}

func TestSchemaValidationCacheKeyByteLimit(t *testing.T) {
	t.Parallel()
	var cache schemaValidationCache
	boundary := schemaValidationKey{path: "schema", canonical: strings.Repeat("x", schemaValidationCacheKeySize-len("schema"))}
	cache.remember(boundary)
	if !cache.contains(boundary) {
		t.Fatal("maximum permitted key rejected")
	}
	oversized := []schemaValidationKey{
		{path: boundary.path, canonical: boundary.canonical + "x"},
		{path: strings.Repeat("p", schemaValidationCacheKeySize+1)},
	}
	for _, key := range oversized {
		cache.remember(key)
		if cache.contains(key) || !cache.contains(boundary) || len(cache.entries) != 1 {
			t.Fatal("oversized key was retained or disturbed existing entry")
		}
	}
	input := value.Map{"extensions": value.Map{"note": strings.Repeat("x", 2*schemaValidationCacheKeySize)}}
	if err := ValidateSchema("schemas/config.schema.json", input); err != nil {
		t.Fatal("oversized valid input rejected", err)
	}
	value.Obj(input["extensions"])["note"] = math.Inf(1)
	if err := ValidateSchema("schemas/config.schema.json", input); err == nil {
		t.Fatal("oversized current invalid input accepted")
	}
}

func TestSchemaValidationCacheConcurrent(t *testing.T) {
	t.Parallel()
	var cache schemaValidationCache
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				key := schemaValidationKey{path: "schema", canonical: fmt.Sprintf("%d/%d", worker, i)}
				cache.remember(key)
				cache.contains(key)
				input := value.Map{"extensions": value.Map{"worker": worker, "value": i}}
				if err := ValidateSchema("schemas/config.schema.json", input); err != nil {
					t.Error(err)
					return
				}
				input["schema_version"] = 99
				if err := ValidateSchema("schemas/config.schema.json", input); err == nil {
					t.Error("concurrent current invalid input accepted")
					return
				}
				if err := ValidateSchema("schemas/config.schema.json", value.Map{}); err != nil {
					t.Error(err)
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	if len(cache.entries) != schemaValidationCacheEntries {
		t.Fatalf("concurrent insertion left %d entries", len(cache.entries))
	}
}

func TestSchemaValidationReadScopeRemainsFresh(t *testing.T) {
	t.Parallel()
	l := loader(t)
	path, err := l.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	for _, timeout := range []any{600, 700, "invalid", 600} {
		input := value.Map{"skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": timeout}}}}
		if err := storage.Write(path, input); err != nil {
			t.Fatal(err)
		}
		for repeat := 0; repeat < 2; repeat++ {
			raw, _, err := l.ReadScope("")
			if timeout == "invalid" {
				if err == nil {
					t.Fatal("changed invalid scope accepted")
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			options := value.Obj(value.Obj(value.Obj(raw["skill_defaults"])["dk-workflows:dk-ci"])["options"])
			if value.Int(options["timeout_seconds"]) != timeout.(int) {
				t.Fatalf("stale scope options: %v", options)
			}
			// Mutating a returned object must not poison subsequent file reads.
			options["timeout_seconds"] = "invalid"
		}
	}
}
