package gitstate

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// VerifyCommitAssessment reads the captured SDK output; map/struct transport
// shapes are compared structurally without changing the original reference.
func VerifyCommitAssessment(ctx context.Context, loc storage.Locations, p CommitPlan) error {
	if len(p.Assessment) == 0 {
		return errors.New("commit preparation lost original semantic evidence")
	}
	original, e := tasks.ValidateNativeReceiptOutput(ctx, loc, p.Task, p.Assessment)
	if e != nil {
		return e
	}
	report, e := value.StructuredReport(string(original))
	if e != nil {
		return e
	}
	if proof := p.PolicyProof; proof != nil {
		if proof.Configuration != p.Governing || report["policy_digest"] != value.MustDigest(proof) {
			return errors.New("commit policy differs from verified assessment")
		}
		if err := proof.Verify(ctx, loc, p.Task); err != nil {
			return err
		}
	} else if report["policy_digest"] != nil {
		return errors.New("commit assessment lost its policy evidence")
	}
	if p.AssessmentCompletion == nil {
		if e = tasks.ValidateChecklistReport(tasks.CompletionChecklist(), report); e != nil {
			return e
		}
	} else {
		inputs, err := tasks.VerifyCommitAssessmentCompletion(ctx, loc, *p.AssessmentCompletion, p.Task, p.Assessment)
		if err != nil {
			return err
		}
		if p.PullRequest != "" || p.PublishedHead != "" ||
			!value.Equal(inputs["workspace"], value.Clone(p.Before)) ||
			!value.Equal(inputs["owned_changes"], p.ReceiptPaths) ||
			!value.Equal(inputs["implementation"], p.Implementation) ||
			inputs["configuration"] != p.Governing || !value.Equal(inputs["commit_rules"], value.Clone(p.Rules)) ||
			value.Obj(inputs["whole_series"])["base"] != p.Base {
			return errors.New("commit assessment completion does not match the original proposed effect")
		}
	}
	if report["complete"] != true || len(value.List(report["concerns"])) > 0 {
		return errors.New("commit assessment incomplete")
	}
	if len(p.RewriteGroups) > 0 {
		if len(p.RewritePasses) > 0 {
			return verifyRewritePasses(ctx, loc, p, report["rewrite_groups"])
		}
		if !value.Equal(report["rewrite_groups"], value.Clone(p.RewriteGroups)) {
			return errors.New("rewrite groups differ from original native assessment")
		}
	} else if len(p.RewritePasses) > 0 || !value.Equal(report["groups"], value.Clone(p.Groups)) {
		return errors.New("commit groups differ from original native assessment")
	}
	return nil
}
func rewriteRecoveryRef(p CommitPlan, suffix string) string {
	return "refs/dk-workflows/commit-preparation/" + p.ID + "/" + suffix
}
func rewriteRecoveryRefMissing(ctx context.Context, directory, ref, expected string) (bool, error) {
	// Never follow or overwrite a foreign symbolic/broken private ref.
	if _, e := controllerGit(ctx, directory, "", nil, "symbolic-ref", "--quiet", ref); e == nil {
		return false, errors.New("rewrite recovery ref became symbolic")
	} else {
		var exit interface{ ExitCode() int }
		if !errors.As(e, &exit) || exit.ExitCode() != 1 {
			return false, e
		}
	}
	raw, e := controllerGit(ctx, directory, "", nil, "for-each-ref", "--format=%(refname)%09%(objectname)%09%(objecttype)", ref)
	if e != nil {
		return false, e
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) == 3 && fields[0] == ref {
			if fields[1] != expected || fields[2] != "commit" {
				return false, errors.New("rewrite recovery ref changed; preserve foreign ref")
			}
			return false, nil
		}
	}
	return true, nil
}
func installRewriteRecoveryRefs(ctx context.Context, directory string, p CommitPlan, fault func(string, CommitPlan) error) error {
	for _, endpoint := range []struct{ suffix, object string }{{"before", p.OriginalHead}, {"after", p.After.Head}} {
		ref := rewriteRecoveryRef(p, endpoint.suffix)
		missing, e := rewriteRecoveryRefMissing(ctx, directory, ref, endpoint.object)
		if e != nil {
			return e
		}
		if missing {
			if _, e = controllerGit(ctx, directory, "", nil, "update-ref", "--no-deref", ref, endpoint.object, strings.Repeat("0", len(endpoint.object))); e != nil {
				return e
			}
		}
		if fault != nil {
			if e = fault("after-"+endpoint.suffix+"-ref", p); e != nil {
				return e
			}
		}
	}
	return nil
}

// Only a known prepared intent at its exact accepted preimage can fill missing
// recovery pins. No source/index/head or existing foreign ref is rewritten.
func (w *Workspace) recoverRewritePreparation(ctx context.Context, r workspaceRecord, p CommitPlan) error {
	if p.RewriteSource == "" {
		return nil
	}
	missing := false
	for _, endpoint := range []struct{ suffix, object string }{{"before", p.OriginalHead}, {"after", p.After.Head}} {
		absent, e := rewriteRecoveryRefMissing(ctx, r.Directory, rewriteRecoveryRef(p, endpoint.suffix), endpoint.object)
		if e != nil {
			return e
		}
		missing = missing || absent
	}
	if !missing {
		return nil
	}
	if r.Commit != p.ID || r.Base != p.Before.Head || r.Receipt != p.ReceiptBefore || !value.Equal(r.Expected, &p.Before) {
		return errors.New("rewrite preparation lost original ownership")
	}
	if e := w.verifyIdentity(ctx, r); e != nil {
		return e
	}
	if e := w.checkSourceOwnership(ctx, r, p.Paths); e != nil {
		return e
	}
	before, e := inspectWorkspaceWithModes(ctx, r.Directory, &p.Before)
	if e != nil || !value.Equal(before, p.Before) || verifyIntegrationParents(r.Directory, p.Parents) != nil {
		return errors.New("rewrite preparation preimage or physical parents changed")
	}
	raw, mode, e := readCommitIndex(filepath.Join(r.GitDirectory, "index"))
	if e != nil || value.Hash(raw) != p.IndexBefore || uint32(mode) != p.IndexMode {
		return errors.New("rewrite preparation original index changed")
	}
	for _, hash := range []string{p.IndexBefore, p.IndexAfter} {
		raw, _, e := readCommitIndex(w.commitIndexPath(hash))
		if e != nil || value.Hash(raw) != hash {
			return errors.New("rewrite preparation lost retained index proof")
		}
	}
	if len(p.Assessment) > 0 || p.AssessmentCompletion != nil {
		if e = VerifyCommitAssessment(ctx, w.locations, p); e != nil {
			return e
		}
	}
	series, e := ValidateCommitSeries(ctx, r.Directory, p.Base, p.After.Head, p.Rules)
	if e != nil {
		return e
	}
	if series["fingerprint"] != p.SeriesFingerprint || series["tree"] != p.Tree {
		return errors.New("rewrite preparation candidate identity changed")
	}
	if e = verifyRewriteObjects(ctx, r.Directory, p); e != nil {
		return e
	}
	if e = installRewriteRecoveryRefs(ctx, r.Directory, p, nil); e != nil {
		return fmt.Errorf("rewrite recovery pins: %w", e)
	}
	return verifyPreparedRewrite(ctx, r.Directory, p)
}
