package main

import "testing"

func TestObservationSubject(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, row := range []struct{ pr, repo, env, host, want string }{
		{"02", "O/R", "", "", "github.com/o/r"},
		{"2", "", "o/r", "git.example.com", "git.example.com/o/r"},
		{"https://github.com/O/R/pull/2", "", "other/project", "", "github.com/o/r"},
		{"https://github.com/o/r/pull/2", "github.com/x/y", "", "", ""},
		{"2", "", "", "", ""},
		{"0", "o/r", "", "", ""},
	} {
		repo, pr, _, err := observationSubject(t.Context(), dir, row.repo, row.pr, "", row.env, row.host)
		if row.want == "" {
			if err == nil {
				t.Fatal(row)
			}
			continue
		}
		if err != nil || repo != row.want || pr != "https://"+repo+"/pull/2" {
			t.Fatal(row, repo, pr, err)
		}
	}
}
