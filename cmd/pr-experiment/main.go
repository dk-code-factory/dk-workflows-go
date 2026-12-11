// pr-experiment collects immutable read-only PR snapshots and runs local comparisons.
package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/dk-code-factory/dk-workflows-go/internal/experiment"
	"os"
	"os/signal"
	"time"
)

func main() {
	root := flag.String("root", "", "artifact directory containing source.git")
	number := flag.Int("pr", 0, "PR number")
	repo := flag.String("repo", "scylladb/python-driver", "GitHub repository")
	prepare := flag.Bool("prepare", false, "collect a read-only immutable snapshot; no model calls")
	runtime := flag.String("runtime", "", "prepared private SDK runtime")
	provider := flag.String("provider", "codex", "codex or claude")
	mode := flag.String("mode", "go", "go or agent scheduling")
	paged := flag.Bool("paged", true, "use bounded evidence pages with a required review coverage gate (false reproduces the legacy small-case cohort)")
	handoffs := flag.Bool("handoffs", false, "use explicit stage dependencies after complete candidate verification (experimental)")
	prefix := flag.String("prefix", "", "import a verified local baseline result's read-only review/verification prefix; charge only fresh downstream work")
	model := flag.String("model", "", "explicit native model; required for producing an importable prefix")
	selective := flag.Bool("selective-source", false, "merge overlapping search context and offer focused read_ranges source tool")
	timeout := flag.Duration("stage-timeout", 4*time.Minute, "deadline per leaf stage")
	flag.Parse()
	if *root == "" || *number <= 0 {
		fmt.Fprintln(os.Stderr, "root and positive pr required")
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	var err error
	if *prepare {
		err = experiment.Prepare(ctx, *root, *repo, *number)
	} else {
		if *runtime == "" {
			fmt.Fprintln(os.Stderr, "runtime required")
			os.Exit(2)
		}
		var r experiment.Run
		r, err = experiment.Execute(ctx, experiment.Options{Root: *root, Runtime: *runtime, Provider: *provider, Mode: *mode, Number: *number, StageTimeout: *timeout, Paged: *paged, Handoffs: *handoffs, Prefix: *prefix, Model: *model, SelectiveSource: *selective})
		fmt.Printf("PR %d %s/%s complete=%v stages=%d receipts=%d seconds=%.1f\n", *number, *provider, *mode, r.Complete, len(r.Stages), len(r.Receipts), r.Seconds)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
