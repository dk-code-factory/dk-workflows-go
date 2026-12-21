package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type deliveryLimitError struct {
	code    string
	message string
}

func (e *deliveryLimitError) Error() string { return e.message }

var (
	errDeliveryContextExhausted = &deliveryLimitError{"context_exhausted", "controller context delivery budget exhausted"}
	errDeliveryPageTooLarge     = &deliveryLimitError{"tool_page_too_large", "controller tool response exceeds the 8 KB page limit"}
	errFreshWorkerContext       = errors.New("assignment exceeds fresh-worker target context; split the investigation")
)

// DeliveryBudget bounds controller-delivered context, including schemas, tool
// arguments/results, instructions and assignment bytes. Provider internals are
// opaque. Output has a separate 8 KB reserve; denied delivery is charged too.
type DeliveryBudget struct {
	mu     sync.Mutex
	used   int
	cancel context.CancelCauseFunc
}

func (b *DeliveryBudget) admit(n int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n < 0 || b.used+n > decisions.MaxContext-decisions.PageBytes {
		if b.cancel != nil {
			b.cancel(errDeliveryContextExhausted)
		}
		return errDeliveryContextExhausted
	}
	b.used += n
	return nil
}
func (b *DeliveryBudget) Wrap(t agents.Tool) agents.Tool {
	execute := t.Execute
	t.Execute = func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := b.admit(len(raw) + 128); err != nil {
			return nil, err
		}
		v, err := execute(ctx, raw)
		if err != nil {
			if e := b.admit(len(err.Error()) + 128); e != nil {
				return nil, e
			}
			return nil, err
		}
		data, e := json.Marshal(v)
		if e != nil {
			return nil, e
		}
		if len(data) > decisions.PageBytes {
			if b.cancel != nil {
				b.cancel(errDeliveryPageTooLarge)
			}
			return nil, errDeliveryPageTooLarge
		}
		if err := b.admit(len(data) + 128); err != nil {
			return nil, err
		}
		return v, nil
	}
	return t
}
func boundAssignment(cfg *agents.AgentConfig, prompt string, cancel context.CancelCauseFunc) error {
	b := &DeliveryBudget{cancel: cancel}
	initial := len(cfg.Instructions) + len(prompt)
	if cfg.OutputSchema != nil {
		data, err := json.Marshal(cfg.OutputSchema)
		if err != nil {
			return err
		}
		initial += len(data) + 128
	}
	for _, t := range cfg.Tools {
		data, err := json.Marshal(t.InputSchema)
		if err != nil {
			return err
		}
		initial += len(t.Name) + len(t.Description) + len(data) + 128
	}
	if initial > decisions.TargetContext-decisions.PageBytes {
		return errFreshWorkerContext
	}
	if err := b.admit(initial); err != nil {
		return err
	}
	for n, t := range cfg.Tools {
		cfg.Tools[n] = b.Wrap(t)
	}
	return nil
}
