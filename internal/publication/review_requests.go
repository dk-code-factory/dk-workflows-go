package publication

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var reviewRecipientKinds = []struct{ payload, collection, name, eventType string }{
	{"reviewers", "users", "login", "User"},
	{"team_reviewers", "teams", "slug", "Team"},
}

// Reserve space under the timeline reader's recovery bound for new events.
const maxReviewRequestEventsBeforeDispatch = 1000

type requestedReviewers struct {
	names      value.Map
	identities value.Map
}

func (p GitHubPublisher) requested(ctx context.Context, request value.Map) (requestedReviewers, error) {
	root, n, err := endpoint(value.String(request["pr"]))
	if err != nil {
		return requestedReviewers{}, err
	}
	raw, err := p.API.Call(ctx, "GET", root+"/pulls/"+n+"/requested_reviewers", nil)
	if err != nil {
		return requestedReviewers{}, err
	}
	result := requestedReviewers{names: value.Map{}, identities: value.Map{}}
	for _, kind := range reviewRecipientKinds {
		list := value.List(value.Obj(raw)[kind.collection])
		if list == nil {
			return requestedReviewers{}, errors.New("incomplete requested reviewer response")
		}
		names := []string{}
		identities := value.Map{}
		for _, rawRecipient := range list {
			recipient := value.Obj(rawRecipient)
			name := value.String(recipient[kind.name])
			key := strings.ToLower(name)
			if _, duplicate := identities[key]; name == "" || duplicate {
				return requestedReviewers{}, errors.New("missing or duplicate review recipient identity")
			}
			names = append(names, name)
			identities[key] = recipient["id"]
		}
		sort.Strings(names)
		result.names[kind.payload] = names
		result.identities[kind.collection] = identities
	}
	return result, nil
}

func reviewRequestSubset(request, requested value.Map) value.Map {
	missing := value.Map{}
	for _, kind := range reviewRecipientKinds {
		names := []any{}
		pending := value.List(value.Clone(requested[kind.payload]))
		for _, name := range value.List(request[kind.payload]) {
			if !containsIdentity(pending, name) {
				names = append(names, name)
			}
		}
		missing[kind.payload] = names
	}
	return missing
}

func hasReviewRecipients(recipients value.Map) bool {
	return len(value.List(recipients["reviewers"]))+len(value.List(recipients["team_reviewers"])) > 0
}

func (current requestedReviewers) confirmedSubset(request, verified value.Map) (value.Map, error) {
	for _, kind := range reviewRecipientKinds {
		ids := value.Obj(verified[kind.collection])
		pending := value.Obj(current.identities[kind.collection])
		for _, raw := range value.List(request[kind.payload]) {
			name := strings.ToLower(value.String(raw))
			id := ids[name]
			currentID, alreadyRequested := pending[name]
			if !positive(id) || (alreadyRequested && !value.Equal(id, currentID)) {
				return nil, fmt.Errorf("requested reviewer %q does not match the verified numeric identity", raw)
			}
		}
	}
	return reviewRequestSubset(request, current.names), nil
}

func (p GitHubPublisher) reviewRequestEvents(ctx context.Context, request value.Map) ([]github.ReviewRequestEvent, error) {
	pr := value.String(request["pr"])
	root, n, err := endpoint(pr)
	if err != nil {
		return nil, err
	}
	number, err := strconv.Atoi(n)
	if err != nil {
		return nil, err
	}
	return github.ReviewRequestEvents(ctx, p.API, strings.TrimPrefix(root, "repos/"), pr, number)
}

func reviewRequestEventIDs(events []github.ReviewRequestEvent) []any {
	ids := make([]any, len(events))
	for i, event := range events {
		ids[i] = event.ID
	}
	return ids
}

func (p GitHubPublisher) prepareReviewRequest(ctx context.Context, request, expected value.Map) error {
	current, err := p.requested(ctx, request)
	if err != nil {
		return err
	}
	expected["requested"] = current.names
	if request["publication_authority"] == nil {
		return nil
	}
	access, err := p.ExplicitAccess(ctx, request, false)
	if err != nil {
		return err
	}
	if request["access_proof"] != value.MustDigest(access) || !value.Equal(request["actor_id"], access["actor"]) {
		return errors.New("review request access or actor changed during preparation")
	}
	recipients := value.Obj(access["recipients"])
	missing, err := current.confirmedSubset(request, recipients)
	if err != nil {
		return err
	}
	var events []github.ReviewRequestEvent
	if hasReviewRecipients(missing) {
		events, err = p.reviewRequestEvents(ctx, request)
		if err != nil {
			return err
		}
		if len(events) > maxReviewRequestEventsBeforeDispatch {
			return errors.New("review request timeline exceeds the preparation bound")
		}
	}
	expected["review_request_timeline"] = value.Map{"prior_ids": reviewRequestEventIDs(events), "recipients": recipients, "dispatch": missing}
	return nil
}

func (p GitHubPublisher) checkReviewRequest(ctx context.Context, request, expected value.Map) error {
	current, err := p.requested(ctx, request)
	if err != nil {
		return err
	}
	if !value.Equal(current.names, expected["requested"]) {
		return errors.New("review requests changed before dispatch")
	}
	timeline := value.Obj(expected["review_request_timeline"])
	if timeline == nil {
		return nil
	}
	missing, err := current.confirmedSubset(request, value.Obj(timeline["recipients"]))
	if err != nil || !value.Equal(missing, timeline["dispatch"]) {
		return errors.Join(err, errors.New("planned review request subset changed before dispatch"))
	}
	if !hasReviewRecipients(missing) {
		return nil
	}
	events, err := p.reviewRequestEvents(ctx, request)
	if err != nil || !value.Equal(reviewRequestEventIDs(events), timeline["prior_ids"]) {
		return errors.Join(err, errors.New("review request timeline changed before dispatch"))
	}
	return nil
}

func (p GitHubPublisher) observeReviewRequest(ctx context.Context, operation, request, expected value.Map) (any, error) {
	timeline := value.Obj(expected["review_request_timeline"])
	if timeline == nil {
		// Older journal entries cannot attribute timeline effects without the
		// original snapshot. Keep their original current-list receipt.
		current, err := p.requested(ctx, request)
		if err != nil {
			return nil, err
		}
		if hasReviewRecipients(reviewRequestSubset(request, current.names)) {
			return nil, errors.New("requested reviewer not observable; do not resend")
		}
		return value.Merge(current.names, value.Map{"head": request["head"]}), nil
	}
	dispatch := value.Obj(timeline["dispatch"])
	receipt := projection(request, "head", "reviewers", "team_reviewers")
	eventIDs := value.Map{}
	receipt["request_event_ids"] = eventIDs
	if !hasReviewRecipients(dispatch) {
		// Every recipient was already pending at preparation and preflight.
		// This operation did not need to send a native request.
		return receipt, nil
	}
	events, err := p.reviewRequestEvents(ctx, request)
	if err != nil {
		return nil, err
	}
	prior := value.List(timeline["prior_ids"])
	if prior == nil || len(events) < len(prior) || !value.Equal(reviewRequestEventIDs(events[:len(prior)]), prior) {
		return nil, errors.New("review request timeline no longer contains the original snapshot; do not resend")
	}
	created, err := time.Parse(time.RFC3339Nano, value.String(operation["created_at"]))
	if err != nil {
		return nil, errors.New("original review request creation time unavailable; do not resend")
	}
	// GitHub event timestamps can have only whole-second precision. Reject
	// older unseen events without excluding a dispatch in the same second.
	earliest := created.Truncate(time.Second)
	retained := value.Obj(value.Obj(operation["receipt"])["request_event_ids"])
	actor := value.Int(request["actor_id"])
	recipients := value.Obj(timeline["recipients"])
	for _, kind := range reviewRecipientKinds {
		verified := value.Obj(recipients[kind.collection])
		observed := value.Map{}
		for _, raw := range value.List(dispatch[kind.payload]) {
			name := strings.ToLower(value.String(raw))
			identity := value.Int(verified[name])
			original := value.Obj(retained[kind.payload])[name]
			for _, event := range events[len(prior):] {
				if event.CreatedAt.Before(earliest) || identity <= 0 || event.Reviewer != identity || event.ReviewerType != kind.eventType {
					continue
				}
				if operation["status"] == "verified" && event.ID != original {
					continue
				}
				if event.Actor == 0 {
					return nil, fmt.Errorf("review request actor for %q is unavailable; do not resend", raw)
				}
				if event.Actor != actor {
					continue
				}
				if observed[name] != nil {
					return nil, fmt.Errorf("review request receipt for %q is ambiguous; do not resend", raw)
				}
				observed[name] = event.ID
			}
			if observed[name] == nil {
				return nil, fmt.Errorf("attributable review request for %q is unavailable; do not resend", raw)
			}
		}
		if len(observed) > 0 {
			eventIDs[kind.payload] = observed
		}
	}
	return receipt, nil
}
