package config

import (
	"runtime"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func BenchmarkCatalog(b *testing.B) {
	Catalog()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		runtime.KeepAlive(Catalog())
	}
}

func BenchmarkCatalogParallel(b *testing.B) {
	Catalog()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			runtime.KeepAlive(Catalog())
		}
	})
}

func BenchmarkCatalogMembership(b *testing.B) {
	for _, skill := range []string{"dk-workflows:dk-alternatives-review", "dk-workflows:dk-pr-feedback-read", ValidationSkill, "test:unknown", "dk-workflows:dk-pr-review-architect"} {
		b.Run(skill, func(b *testing.B) {
			bundled(skill)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				runtime.KeepAlive(bundled(skill))
			}
		})
	}
}

func BenchmarkCatalogDefaults(b *testing.B) {
	for _, skill := range []string{"dk-workflows:dk-ci", "dk-workflows:dk-pr-review", "test:custom"} {
		b.Run(skill, func(b *testing.B) {
			if _, err := Defaults(skill); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				m, err := Defaults(skill)
				if err != nil {
					b.Fatal(err)
				}
				runtime.KeepAlive(m)
			}
		})
	}
}

func BenchmarkCatalogValidateOptions(b *testing.B) {
	for _, skill := range []string{"dk-workflows:dk-ci", "test:custom"} {
		b.Run(skill, func(b *testing.B) {
			options := value.Map{"timeout_seconds": 600}
			if err := ValidateOptions(skill, options); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if err := ValidateOptions(skill, options); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkCatalogEffective(b *testing.B) {
	for _, skill := range []string{"dk-workflows:dk-ci", "dk-workflows:dk-pr-iter"} {
		b.Run(skill, func(b *testing.B) {
			l := Loader{Locations: storage.Locations{Home: b.TempDir()}}
			if _, err := l.Effective(skill, "", "", nil); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				result, err := l.Effective(skill, "", "", nil)
				if err != nil {
					b.Fatal(err)
				}
				runtime.KeepAlive(result)
			}
		})
	}
}
