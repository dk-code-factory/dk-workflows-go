package github

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// StableFeedback brackets one complete nested thread read with a second
// collection of every surface. A comment edit need not move the PR head.
func StableFeedback(ctx context.Context, api API, p Pull) (value.Map, error) {
	read := func() (value.Map, error) {
		conversation, err := Conversation(ctx, api, p)
		if err != nil {
			return nil, err
		}
		for _, kind := range []string{"comments", "reviews", "inline_comments"} {
			ids := map[int]bool{}
			for _, raw := range value.List(conversation[kind]) {
				row := value.Obj(raw)
				id := value.Int(row["id"])
				if id <= 0 || !value.Equal(id, row["id"]) || ids[id] {
					return nil, errors.New("missing or repeated feedback identity in " + kind)
				}
				ids[id] = true
			}
		}
		threads, err := Threads(ctx, api, p)
		if err != nil {
			return nil, err
		}
		conversation["threads"] = threads
		return conversation, nil
	}
	first, err := read()
	if err != nil {
		return nil, err
	}
	digest := value.MustDigest(first)
	second, err := read()
	if err != nil {
		return nil, err
	}
	if digest != value.MustDigest(second) {
		return nil, errors.New("PR discussion changed while collecting feedback, refresh the snapshot")
	}
	return second, nil
}
