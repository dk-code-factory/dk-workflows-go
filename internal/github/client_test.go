package github

import (
	"context"
	"fmt"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"strings"
	"testing"
)

type apiFunc func(context.Context, string, string, value.Map) (any, error)

func (f apiFunc) Call(ctx context.Context, m, p string, b value.Map) (any, error) {
	return f(ctx, m, p, b)
}
func TestPaginationRejectsChangingCountAndTruncation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"changed", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			api := apiFunc(func(ctx context.Context, m, p string, b value.Map) (any, error) {
				list := make([]any, 100)
				count := 101
				if strings.Contains(p, "page=2") {
					list = []any{}
					if mode == "changed" {
						count = 102
					}
				}
				return value.Map{"total_count": count, "runs": list}, nil
			})
			if _, e := Pages(context.Background(), api, "runs", "runs"); e == nil {
				t.Fatal("accepted incomplete listing")
			}
		})
	}
}
func TestLiveTargetTipDistinctFromHistoricalBase(t *testing.T) {
	t.Parallel()
	api := apiFunc(func(ctx context.Context, m, p string, b value.Map) (any, error) {
		switch p {
		case "repos/o/r/pulls/1":
			return value.Map{"number": 1, "html_url": "https://github.com/o/r/pull/1", "user": value.Map{"id": 7}, "head": value.Map{"sha": "head", "ref": "feature", "repo": value.Map{"full_name": "o/r"}}, "base": value.Map{"sha": "historical", "ref": "main", "repo": value.Map{"full_name": "o/r"}}}, nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": "live-tip"}}, nil
		}
		return nil, fmt.Errorf("unexpected %s", p)
	})
	p, e := FetchPull(context.Background(), api, "github.com/o/r", "https://github.com/o/r/pull/1")
	if e != nil || p.Base != "historical" || p.BaseTip != "live-tip" {
		t.Fatal(p, e)
	}
}
