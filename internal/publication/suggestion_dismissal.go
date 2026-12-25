package publication

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func sourceFromSnapshot(snapshot value.Map) (github.Suggestion, error) {
	var source github.Suggestion
	data, err := json.Marshal(snapshot["source"])
	if err == nil {
		err = json.Unmarshal(data, &source)
	}
	return source, err
}

func (p SuggestionPublisher) prepareDismissal(ctx context.Context, raw value.Map) (value.Map, value.Map, error) {
	if p.Web == nil {
		return nil, nil, errors.New("authenticated GitHub web session required for finding dismissal")
	}
	request := value.Clone(raw).(value.Map)
	if !positive(request["comment_id"]) || !value.Text(request["reason"]) || !value.Text(request["source_hash"]) {
		return nil, nil, errors.New("dismissal requires original comment ID, source hash and explanation")
	}
	if err := p.authorize(ctx, request); err != nil {
		return nil, nil, err
	}
	snapshot, err := p.InspectSuggestion(ctx, value.String(request["pr"]), value.Int(request["comment_id"]))
	if err != nil {
		return nil, nil, err
	}
	if snapshot["source_hash"] != request["source_hash"] || (request["head"] != nil && request["head"] != snapshot["head"]) {
		return nil, nil, errors.New("suggestion or PR changed; reassess dismissal")
	}
	request["head"] = snapshot["head"]
	if request["dismissal_reason"] == nil {
		request["dismissal_reason"] = "WONT_FIX"
	}
	source, err := sourceFromSnapshot(snapshot)
	if err != nil {
		return nil, nil, err
	}
	pull, err := suggestionPull(ctx, p.API, value.String(request["pr"]))
	if err != nil {
		return nil, nil, err
	}
	state, err := p.Web.Inspect(ctx, pull, source)
	if err != nil {
		return nil, nil, err
	}
	actor, err := p.actor(ctx)
	if err != nil {
		return nil, nil, err
	}
	if !value.Equal(state["actor"], projection(actor, "id", "login")) {
		return nil, nil, errors.New("GitHub web session actor disagrees with gh account")
	}
	if state["is_dismissed"] != false || state["viewer_can_dismiss"] != true || !automatedReason(state, request["dismissal_reason"]) {
		return nil, nil, errors.New("finding is already dismissed, permission is unavailable, or dismissal reason is invalid")
	}
	snapshot["web_finding"] = state
	snapshot["actor"] = projection(actor, "id", "login")
	return snapshot, request, nil
}

func automatedReason(state value.Map, reason any) bool {
	for _, option := range value.List(state["dismissal_options"]) {
		if option == reason {
			return true
		}
	}
	return false
}

func dismissalRecord(operation value.Map) (value.Map, value.Map, error) {
	record := value.Obj(operation["request"])
	request, expected := value.Obj(record["approved"]), value.Obj(record["expected"])
	if record["kind"] != "dismiss-suggestion" || request["kind"] != record["kind"] || record["target"] != request["pr"] || expected["head"] != request["head"] || expected["source_hash"] != request["source_hash"] || value.Obj(expected["web_finding"]) == nil {
		return nil, nil, errors.New("dismissal publication identity changed")
	}
	return request, expected, nil
}

func (p SuggestionPublisher) checkDismissal(ctx context.Context, operation value.Map, verified bool) error {
	request, expected, err := dismissalRecord(operation)
	if err != nil {
		return err
	}
	if err := p.authorize(ctx, request); err != nil {
		return err
	}
	if p.Web == nil {
		return errors.New("authenticated GitHub web session required; restore it and reconcile")
	}
	if !verified {
		current, approved, err := p.prepareDismissal(ctx, request)
		if err != nil {
			return err
		}
		if !value.Equal(current, expected) || !value.Equal(approved, request) {
			return errors.New("finding, actor or PR changed before dismissal")
		}
		return nil
	}
	actor, err := p.actor(ctx)
	if err != nil {
		return err
	}
	if !value.Equal(expected["actor"], projection(actor, "id", "login")) {
		return errors.New("dismissal actor changed")
	}
	pull, err := suggestionPull(ctx, p.API, value.String(request["pr"]))
	if err != nil {
		return err
	}
	if err := p.checkSuggestionSource(ctx, pull, expected); err != nil {
		return err
	}
	if pull.Head != expected["head"] || pull.BaseTip != expected["target"] || pull.HeadRepository != expected["head_repository"] || pull.HeadRef != expected["head_ref"] || pull.Base != expected["base"] || pull.BaseRef != expected["base_ref"] || pull.Draft != expected["draft"] {
		return errors.New("dismissal receipt is historical; PR changed")
	}
	return nil
}

func (p SuggestionPublisher) sendDismissal(ctx context.Context, operation value.Map) (any, error) {
	request, expected, err := dismissalRecord(operation)
	if err != nil {
		return nil, BeforeDispatch(err)
	}
	if err := p.checkDismissal(ctx, operation, false); err != nil {
		return nil, BeforeDispatch(err)
	}
	source, err := sourceFromSnapshot(expected)
	if err != nil {
		return nil, BeforeDispatch(err)
	}
	pull, err := suggestionPull(ctx, p.API, value.String(request["pr"]))
	if err != nil {
		return nil, BeforeDispatch(err)
	}
	if err := p.Web.Dismiss(ctx, pull, source, value.Obj(expected["web_finding"]), value.String(request["dismissal_reason"]), value.String(request["reason"])); err != nil {
		return nil, err
	}
	return value.Map{"automated_id": value.Obj(expected["web_finding"])["automated_id"]}, nil
}

func (p SuggestionPublisher) observeDismissal(ctx context.Context, operation value.Map) (any, error) {
	request, expected, err := dismissalRecord(operation)
	if err != nil {
		return nil, err
	}
	if p.Web == nil {
		return nil, errors.New("restore GitHub web session to reconcile dismissal")
	}
	pull, err := suggestionPull(ctx, p.API, value.String(request["pr"]))
	if err != nil {
		return nil, err
	}
	source, err := github.FetchSuggestion(ctx, p.API, pull, value.Int(request["comment_id"]))
	if err != nil {
		return nil, err
	}
	if source.URL != value.Obj(expected["source"])["url"] || source.Author != value.Obj(expected["source"])["author"] {
		return nil, errors.New("original dismissal source identity changed")
	}
	state, err := p.Web.Inspect(ctx, pull, source)
	if err != nil {
		return nil, err
	}
	original := value.Obj(expected["web_finding"])
	if state["automated_id"] != original["automated_id"] || state["source"] != original["source"] || state["is_dismissed"] != true || state["dismissal_reason"] != request["dismissal_reason"] || state["dismissed_by"] != value.Obj(expected["actor"])["login"] || !value.Equal(state["actor"], expected["actor"]) {
		return nil, errors.New("dismissal not observable for original finding, reason and actor; do not resend")
	}
	return value.Map{"automated_id": state["automated_id"], "comment_id": request["comment_id"], "source": source.URL, "dismissed": true, "dismissal_reason": request["dismissal_reason"], "dismissed_by": state["dismissed_by"], "resolution_note_verified": false}, nil
}
