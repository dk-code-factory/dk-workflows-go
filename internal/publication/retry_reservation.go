package publication

import (
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ValidateUserRetry accepts only the original authorization and its source.
// The enclosing operation supplies the exact PR, head, run and attempt.
func ValidateUserRetry(raw any) error {
	user := value.Obj(raw)
	if len(user) != 3 || !value.Text(user["request_id"]) || !value.Text(user["authorization"]) || !value.Text(user["source"]) {
		return errors.New("user_retry requires request_id, authorization and source")
	}
	return nil
}

type retryAccount struct {
	limit, charged int
	prior          value.Map
}

func retryAccountFor(existing []value.Map, approved value.Map) (retryAccount, error) {
	account := retryAccount{limit: value.Int(approved["automatic_limit"])}
	if !value.Equal(account.limit, approved["automatic_limit"]) || account.limit < 0 || account.limit > 3 {
		return account, errors.New("automatic retry limit must be 0..3")
	}
	user := value.Obj(approved["user_retry"])
	if raw, ok := approved["user_retry"]; ok {
		if err := ValidateUserRetry(raw); err != nil {
			return account, err
		}
	}
	for _, row := range existing {
		req := value.Obj(row["request"])
		if req["kind"] != "ci-rerun" || row["status"] == "not_applied" {
			continue
		}
		a := value.Obj(req["approved"])
		sameRun := value.Equal(a["run_id"], approved["run_id"])
		sameAttempt := sameRun && a["head"] == approved["head"] && value.Equal(a["attempt"], approved["attempt"])
		old := value.Obj(a["user_retry"])
		if raw, ok := a["user_retry"]; ok {
			if err := ValidateUserRetry(raw); err != nil {
				return account, err
			}
			if sameRun && user != nil && old["request_id"] == user["request_id"] && (!sameAttempt || !value.Equal(old, user)) {
				return account, errors.New("user retry already bound to another attempt or authorization")
			}
		}
		if a["head"] != approved["head"] {
			continue
		}
		automatic := old == nil
		if row["preparations"] != nil || a["preparations_digest"] != nil {
			if len(value.List(row["preparations"])) == 0 || value.MustDigest(row["preparations"]) != a["preparations_digest"] {
				return account, errors.New("retry preparation history missing or changed")
			}
		}
		for _, raw := range value.List(row["preparations"]) {
			previous := value.Obj(raw)
			original := value.Obj(previous["request"])
			prior := value.Obj(original["approved"])
			if previous["request_hash"] != value.MustDigest(original) || original["target"] != req["target"] || original["kind"] != req["kind"] || prior["head"] != a["head"] || !value.Equal(prior["run_id"], a["run_id"]) || !value.Equal(prior["attempt"], a["attempt"]) || prior["user_retry"] != nil && !value.Equal(prior["user_retry"], old) {
				return account, errors.New("retry preparation history changed")
			}
			automatic = automatic || prior["user_retry"] == nil
		}
		if automatic {
			account.charged++
		}
		if raw := a["automatic_limit"]; raw != nil {
			n := value.Int(raw)
			if !value.Equal(n, raw) || n < 0 || n > 3 {
				return account, errors.New("invalid retained retry limit")
			}
			account.limit = min(account.limit, n)
		}
		if sameAttempt {
			if account.prior != nil || a["diagnosis"] == nil {
				return account, errors.New("attempt belongs to an existing rerun controller")
			}
			if old != nil && user != nil && !value.Equal(old, user) {
				return account, errors.New("different user authorization already retained for this attempt")
			}
			account.prior = row
		}
	}
	return account, nil
}

// CheckRetryReservation repeats the same accounting under the dispatch lock.
func CheckRetryReservation(existing []value.Map, op value.Map) error {
	a := value.Obj(value.Obj(op["request"])["approved"])
	account, err := retryAccountFor(existing, a)
	if err != nil {
		return err
	}
	if account.prior == nil || account.prior["operation_id"] != op["operation_id"] || account.prior["request_hash"] != op["request_hash"] || a["user_retry"] == nil && account.charged > account.limit {
		return errors.New("retry reservation missing or allowance exhausted")
	}
	return nil
}

// Called with both target locks held. A lower ceiling survives subsequent
// preparations. Pending and verified operations cannot be rewritten.
func reserveRetry(account retryAccount, request value.Map) (value.Map, error) {
	approved := value.Obj(request["approved"])
	prior := account.prior
	if prior != nil {
		if prior["status"] != "prepared" {
			return prior, nil
		}
		if prior["intent"] != nil || prior["response"] != nil || prior["receipt"] != nil {
			return nil, errors.New("uncertain rerun operation")
		}
		original := value.Obj(value.Obj(prior["request"])["approved"])
		if original["user_retry"] != nil && approved["user_retry"] == nil {
			return nil, errors.New("resume the original explicit retry")
		}
		approved["automatic_limit"] = account.limit
		if original["preparations_digest"] != nil {
			approved["preparations_digest"] = original["preparations_digest"]
		}
		path := value.String(prior["operation"])
		next := value.Clone(prior).(value.Map)
		delete(next, "operation")
		next["request"], next["request_hash"] = request, value.MustDigest(request)
		if next["request_hash"] != prior["request_hash"] {
			next["preparations"] = append(value.List(next["preparations"]), value.Map{"request": prior["request"], "request_hash": prior["request_hash"]})
			approved["preparations_digest"] = value.MustDigest(next["preparations"])
			next["request_hash"] = value.MustDigest(request)
			next["reconcile_argv"] = retryReconcileArgs(value.String(request["target"]), path, approved)
			if err := storage.Write(path, next); err != nil {
				return nil, err
			}
		}
		if approved["user_retry"] == nil && account.charged > account.limit {
			return nil, errors.New("automatic retry allowance exhausted")
		}
		next["operation"] = path
		return next, nil
	}
	if approved["user_retry"] == nil && account.charged >= account.limit {
		return nil, errors.New("automatic retry allowance exhausted")
	}
	return nil, nil
}

func retryReconcileArgs(target, path string, approved value.Map) []string {
	argv := []string{"dk-workflows", "ci", "retry", "reconcile", "--operation", path, "--pr", target, "--head", value.String(approved["head"])}
	if upstream := value.String(approved["upstream"]); upstream != "" {
		argv = append(argv, "--upstream", upstream)
	}
	return argv
}
