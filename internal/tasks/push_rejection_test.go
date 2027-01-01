package tasks

import (
	"strings"
	"testing"
)

func TestExactRefRejection(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("a", 40)
	for _, branch := range []string{"topic", "topic/part", "topic\u2028part", "topic\u00a0part"} {
		ref := "refs/heads/" + branch
		row := "!\t" + commit + ":" + ref + "\t[remote rejected] (hook declined)"
		legacy := " ! [rejected] " + commit + " -> " + branch + " (stale info)"
		for _, streams := range [][]string{{"To repo\n" + row + "\nDone\n", "error: failed to push some refs"}, {"", legacy}, {"remote: " + row, strings.Replace(legacy, " -> "+branch, " -> "+ref, 1)}} {
			if !exactRefRejection(commit, ref, streams...) {
				t.Fatal(streams)
			}
		}
		for _, streams := range [][]string{{row, legacy}, {row, row}, {row, "Everything up-to-date"}, {"remote: " + row}, {row, "=\t" + commit + ":" + ref + "\t[up to date]"}, {strings.Replace(row, ref, ref+"2", 1)}, {strings.Replace(row, commit, "other", 1)}, {strings.Replace(row, "remote rejected", "remote failure", 1)}, {strings.TrimSuffix(row, " (hook declined)")}, {"error: failed to push some refs"}, {"", ""}} {
			if exactRefRejection(commit, ref, streams...) {
				t.Fatal(streams)
			}
		}
	}
}
