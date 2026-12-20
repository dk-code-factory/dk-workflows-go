package github

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const draftStateQuery = `query($owner:String!,$name:String!,$number:Int!){
  viewer{databaseId}
  repository(owner:$owner,name:$name){pullRequest(number:$number){
    id url headRefOid baseRefOid isDraft state
    timelineItems(last:2,itemTypes:[READY_FOR_REVIEW_EVENT,CONVERT_TO_DRAFT_EVENT]){
      nodes{
        __typename
        ... on ReadyForReviewEvent{id actor{... on User{databaseId}}}
        ... on ConvertToDraftEvent{id actor{... on User{databaseId}}}
      }
    }
  }}
}`

const markReadyMutation = `mutation($id:ID!,$operation:String!){
  markPullRequestReadyForReview(input:{pullRequestId:$id,clientMutationId:$operation}){
    clientMutationId pullRequest{id isDraft}
  }
}`
const convertToDraftMutation = `mutation($id:ID!,$operation:String!){
  convertPullRequestToDraft(input:{pullRequestId:$id,clientMutationId:$operation}){
    clientMutationId pullRequest{id isDraft}
  }
}`

type DraftEvent struct {
	ID, Kind string
	Actor    int
}

type DraftState struct {
	Node   string
	Viewer int
	Events []DraftEvent
}

// ObserveDraftState pairs a stable PR node with its latest state changes. A
// second consecutive transition cannot stand in for the journaled transition.
func ObserveDraftState(ctx context.Context, api API, p Pull) (DraftState, error) {
	var state DraftState
	parts := strings.Split(p.Repository, "/")
	if api == nil || len(parts) != 2 || p.Number <= 0 {
		return state, errors.New("draft state requires a known GitHub pull request")
	}
	data, err := graph(ctx, api, draftStateQuery, value.Map{"owner": parts[0], "name": parts[1], "number": p.Number})
	if err != nil {
		return state, err
	}
	row := value.Obj(value.Obj(data["repository"])["pullRequest"])
	state.Node = value.String(row["id"])
	viewer := value.Obj(data["viewer"])["databaseId"]
	state.Viewer = value.Int(viewer)
	draft, known := row["isDraft"].(bool)
	if state.Node == "" || state.Viewer < 1 || !value.Equal(viewer, state.Viewer) || !known || draft != p.Draft ||
		!strings.EqualFold(value.String(row["url"]), p.URL) || row["headRefOid"] != p.Head || row["baseRefOid"] != p.Base || row["state"] != "OPEN" {
		return state, errors.New("GitHub draft observation disagrees with the current PR lifecycle")
	}
	nodes := value.List(value.Obj(row["timelineItems"])["nodes"])
	if nodes == nil || len(nodes) > 2 {
		return state, errors.New("GitHub draft timeline is incomplete")
	}
	for _, raw := range nodes {
		event := value.Obj(raw)
		e := DraftEvent{ID: value.String(event["id"]), Kind: value.String(event["__typename"]), Actor: value.Int(value.Obj(event["actor"])["databaseId"])}
		if e.ID == "" || (e.Kind != "ReadyForReviewEvent" && e.Kind != "ConvertToDraftEvent") ||
			(len(state.Events) != 0 && state.Events[0].ID == e.ID) {
			return state, errors.New("GitHub draft timeline identity is invalid")
		}
		state.Events = append(state.Events, e)
	}
	if latest := state.Latest(); latest.ID != "" && (latest.Kind == "ConvertToDraftEvent") != draft {
		return state, errors.New("GitHub draft timeline does not reflect the observed state")
	}
	return state, nil
}

func (s DraftState) Latest() DraftEvent {
	if len(s.Events) != 0 {
		return s.Events[len(s.Events)-1]
	}
	return DraftEvent{}
}

func (s DraftState) TransitionAfter(prior string, actor int, draft bool) (DraftEvent, error) {
	latest := s.Latest()
	if latest.ID == "" || latest.ID == prior || latest.Actor != actor || (latest.Kind == "ConvertToDraftEvent") != draft {
		return DraftEvent{}, errors.New("draft transition effect cannot be attributed to the journaled actor")
	}
	if (prior == "" && len(s.Events) != 1) || (prior != "" && (len(s.Events) != 2 || s.Events[0].ID != prior)) {
		return DraftEvent{}, errors.New("draft transition did not immediately follow the journaled predecessor")
	}
	return latest, nil
}

// ChangeDraftState sends one GitHub mutation. GitHub supports no expected-head
// input here. The caller must compare current head/base and draft on both sides.
func ChangeDraftState(ctx context.Context, api API, node, operation string, draft bool) (value.Map, error) {
	query, field := markReadyMutation, "markPullRequestReadyForReview"
	if draft {
		query, field = convertToDraftMutation, "convertPullRequestToDraft"
	}
	data, err := graph(ctx, api, query, value.Map{"id": node, "operation": operation})
	if err != nil {
		return nil, err
	}
	m := value.Obj(data[field])
	p := value.Obj(m["pullRequest"])
	if m["clientMutationId"] != operation || p["id"] != node || p["isDraft"] != draft {
		return nil, errors.New("GitHub draft mutation response is incomplete")
	}
	return value.Map{"operation": operation, "node": node, "draft": draft}, nil
}
