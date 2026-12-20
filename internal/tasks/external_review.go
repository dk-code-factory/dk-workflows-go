package tasks

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func ReviewDispatch(fingerprint, claim string) string {
	return value.MustDigest(value.Map{"kind": "external-review", "capture": fingerprint, "claim": claim})
}

// AdmitExternalReview records the possibility of an external charge in the
// existing claim before sending. Re-entering that claim can only observe the
// prior dispatch, or send if it never reached this boundary.
func (s *Store) AdmitExternalReview(ctx context.Context, c Capture, id string) (bool, error) {
	first := false
	err := s.externalReviewClaim(ctx, c, id, func(claim, attempt value.Map) error {
		dispatch := ReviewDispatch(c.Fingerprint, id)
		if marker := value.Obj(claim["go_external_review"]); marker != nil {
			if marker["dispatch"] != dispatch || !value.Equal(attempt["go_external_review"], marker) {
				return errors.New("retained external review dispatch is invalid")
			}
			return nil
		}
		if claim["go_external_review"] != nil || attempt["go_external_review"] != nil {
			return errors.New("damaged external review dispatch evidence")
		}
		marker := value.Map{"dispatch": dispatch}
		claim["go_external_review"], attempt["go_external_review"] = marker, marker
		first = true
		return nil
	})
	return first, err
}

func (s *Store) ObserveExternalReviewHandle(ctx context.Context, c Capture, id, handle string) error {
	return s.externalReviewClaim(ctx, c, id, func(claim, attempt value.Map) error {
		marker := value.Obj(claim["go_external_review"])
		if marker["dispatch"] != ReviewDispatch(c.Fingerprint, id) || !value.Equal(marker, attempt["go_external_review"]) ||
			!value.Text(handle) || marker["handle"] != nil && marker["handle"] != handle {
			return errors.New("original external review handle changed")
		}
		marker["handle"] = handle
		attempt["go_external_review"] = marker
		return nil
	})
}

func (s *Store) externalReviewClaim(ctx context.Context, c Capture, id string, fn func(value.Map, value.Map) error) error {
	return s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[c.Key])
		claim := value.Obj(entry["claim"])
		attempts := value.List(entry["attempts"])
		if !value.Text(id) || claim["id"] != id || claim["fingerprint"] != c.Fingerprint || len(attempts) == 0 ||
			value.Obj(c.Components["go_external_review"]) == nil || !value.Equal(c.Components, entry["components"]) {
			return errors.New("external review requires its active original claim")
		}
		attempt := value.Obj(attempts[len(attempts)-1])
		if attempt["id"] != id || attempt["status"] != "started" {
			return errors.New("external review attempt identity changed")
		}
		return fn(claim, attempt)
	})
}

func assessReviewReceipt(components, claim, root, contract value.Map) value.Map {
	r := value.Obj(root["receipt"])
	review := value.Obj(components["native_review"])
	source := value.Obj(contract["source"])
	ref := value.Map{"kind": "external-review", "handle": root["handle"], "receipt_digest": value.MustDigest(r),
		"reviewer": contract["reviewer"], "head": source["head"]}
	if r["protocol"] != "dk-review-v1" || r["reviewer"] != contract["reviewer"] || r["version"] != review["skill_version"] ||
		r["model"] != contract["model"] || r["effort"] != contract["effort"] || r["scope"] != contract["scope"] ||
		r["claim_dispatch"] != ReviewDispatch(value.String(claim["fingerprint"]), value.String(claim["id"])) || r["capture"] != claim["fingerprint"] ||
		r["pr"] != source["pr"] || r["repository"] != source["repository"] || r["head"] != source["head"] || r["base"] != source["base"] || r["target"] != source["target"] || r["handle"] != root["handle"] ||
		r["state"] != "completed" || r["output_sha256"] != root["output_sha256"] ||
		!workflowHash.MatchString(value.String(r["request_sha256"])) || !value.Text(r["principal"]) ||
		!value.Text(r["terminal_receipt"]) || !value.Equal(ref, root["native_result"]) {
		return diagnostic("external_review_receipt_mismatch")
	}
	marker := value.Obj(claim["go_external_review"])
	if marker["dispatch"] != r["claim_dispatch"] || marker["handle"] != r["handle"] {
		return diagnostic("external_review_dispatch_mismatch")
	}
	return nil
}
