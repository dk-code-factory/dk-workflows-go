package plugin

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// The manager owns association while it still owns the original workflow lock.
// A model/transport success cannot manufacture the journal's actual receipt.
func (m *Manager) initialDevelopmentPR(ctx context.Context, id string, in Input, result value.Map) (*DevelopmentPR, error) {
	if in.Development == nil || in.Development.InitialPublication == nil || !in.Development.LinkPR {
		return nil, errors.New("original initial publication/link authority unavailable")
	}
	published := value.Obj(value.Obj(result["report"])["initial_publication"])
	journal, err := publication.New(m.locations, in.Directory)
	if err != nil {
		return nil, err
	}
	op, err := journal.Load(value.String(published["operation"]))
	if err != nil {
		return nil, err
	}
	if response, err := journal.Response(value.String(published["operation"])); err != nil || response == nil {
		return nil, errors.Join(err, errors.New("initial publication original result unavailable"))
	}

	record := value.Obj(op["request"])
	approved := value.Obj(record["approved"])
	receipt := value.Obj(op["receipt"])
	if op["status"] != "verified" || record["kind"] != "initial-draft" || record["target"] != "initial:"+in.SelectedDevelopment.Repository+":"+id || approved["request"] != id || approved["publication"] != value.MustDigest(in.Development.InitialPublication) || receipt["pr"] != published["pr"] || receipt["head"] != published["head"] || receipt["base"] != published["base"] || receipt["draft"] != true {
		return nil, errors.New("initial publication journal receipt missing or changed")
	}
	pr := value.String(receipt["pr"])
	if in.LinkedPR != "" && in.LinkedPR != pr {
		return nil, errors.New("original request already associated with another PR")
	}
	repository := in.SelectedDevelopment.Repository
	pin, err := github.ObserveLifecycle(ctx, m.api(repository, in.Directory), repository, pr)
	if err != nil {
		control, openErr := tasks.OpenWorkflow(m.locations, id, in.Directory)
		if openErr != nil {
			return nil, errors.Join(err, openErr)
		}
		return nil, InitialPublicationStop(ctx, control, id, in.Development.InitialPublication, err)
	}
	if !pin.Pull.Draft || pin.Pull.Head != receipt["head"] || pin.Pull.BaseTip != receipt["base"] || pin.Pull.BaseRef != in.Development.InitialPublication.Base || pin.Pull.HeadRef != "dk-workflows/"+id || !strings.EqualFold(pin.Pull.HeadRepository, strings.SplitN(repository, "/", 2)[1]) {
		return nil, errors.New("initial association requires exact open draft/head/source/base")
	}
	if err = github.RequireWriteAccess(ctx, m.api(repository, in.Directory), pin.Pull); err != nil {
		return nil, err
	}
	store, err := tasks.New(m.locations, repository, pr, in.Directory)
	if err != nil {
		return nil, err
	}
	if err = store.BindDevelopment(ctx, id, repository); err != nil {
		return nil, err
	}
	return &DevelopmentPR{Repository: repository, URL: pr, Head: pin.Pull.Head, Base: pin.Pull.Base, Observed: time.Now().UTC()}, nil
}
