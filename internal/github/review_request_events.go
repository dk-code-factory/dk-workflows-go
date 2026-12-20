package github

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const reviewRequestEventsQuery = `query($owner:String!,$name:String!,$number:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$number){url timelineItems(first:100,after:$cursor,itemTypes:[REVIEW_REQUESTED_EVENT]){nodes{... on ReviewRequestedEvent{id createdAt pullRequest{url} actor{... on User{databaseId}} requestedReviewer{__typename ... on User{databaseId} ... on Team{databaseId}}}} pageInfo{hasNextPage endCursor}}}}}`

type ReviewRequestEvent struct {
	ID           string
	Actor        int
	Reviewer     int
	ReviewerType string
	CreatedAt    time.Time
}

// ReviewRequestEvents returns a bounded, complete PR timeline projection.
// Deleted and unsupported actors or reviewers remain visible by event ID but
// have no numeric identity that a caller can use for attribution.
func ReviewRequestEvents(ctx context.Context, api API, repository, pr string, number int) ([]ReviewRequestEvent, error) {
	owner, name, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || name == "" || number <= 0 {
		return nil, errors.New("invalid review request timeline target")
	}
	variables := value.Map{"owner": owner, "name": name, "number": number, "cursor": nil}
	events := []ReviewRequestEvent{}
	cursors, ids := map[string]bool{}, map[string]bool{}
	for range 20 {
		data, err := graph(ctx, api, reviewRequestEventsQuery, variables)
		if err != nil {
			return nil, err
		}
		pull := value.Obj(value.Obj(data["repository"])["pullRequest"])
		if !strings.EqualFold(value.String(pull["url"]), pr) {
			return nil, errors.New("review request timeline PR differs from the requested PR")
		}
		nodes, cursor, more, err := page(value.Obj(pull["timelineItems"]), cursors)
		if err != nil {
			return nil, err
		}
		for _, raw := range nodes {
			event := value.Obj(raw)
			id := value.String(event["id"])
			created, err := time.Parse(time.RFC3339, value.String(event["createdAt"]))
			if !value.Text(id) || ids[id] || err != nil || !strings.EqualFold(value.String(value.Obj(event["pullRequest"])["url"]), pr) {
				return nil, errors.New("missing, duplicate or cross-PR review request event")
			}
			ids[id] = true
			reviewer := value.Obj(event["requestedReviewer"])
			events = append(events, ReviewRequestEvent{
				ID: id, Actor: reviewRequestDatabaseID(value.Obj(event["actor"])),
				Reviewer: reviewRequestDatabaseID(reviewer), ReviewerType: value.String(reviewer["__typename"]), CreatedAt: created,
			})
		}
		if !more {
			return events, nil
		}
		variables["cursor"] = cursor
	}
	return nil, errors.New("review request timeline exceeded the observation bound")
}

func reviewRequestDatabaseID(entity value.Map) int {
	if id := value.Int(entity["databaseId"]); id > 0 && value.Equal(entity["databaseId"], id) {
		return id
	}
	return 0
}
