package config

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func guidanceInputs(ctx context.Context, checkout string, policy SourcePolicy) (value.Map, error) {
	if checkout == "" {
		return nil, errors.New("checkout required for instruction selection")
	}
	root, err := guidanceRoot(ctx, checkout)
	if err != nil {
		return nil, err
	}
	inventory := SetupInventory{Policy: policy, Complete: true}
	if err := inventory.discoverGuidance(ctx, root, false, &SetupWork{}); err != nil {
		return nil, err
	}
	if len(inventory.Unresolved) > 0 {
		return nil, errors.New("restore selected configuration guidance before applying settings")
	}
	inputs := value.Map{}
	for _, source := range append(inventory.Sources, inventory.Ancestors...) {
		if source.Selected || source.Kind == "host-ancestor" {
			inputs["guidance/"+source.Path] = source.Fingerprint
		}
	}
	return inputs, nil
}

// Bind the files that would govern the checkout under the proposed selection.
// The separate batch input revision still protects the old policy itself.
func (b *DomainBatch) instructionFingerprint(ctx context.Context, repository, checkout string) (string, error) {
	for _, op := range b.Operations {
		if op["domain"] != "instruction-sources" {
			continue
		}
		data, err := projectDomain(op, repository, nil)
		if err != nil {
			return "", err
		}
		raw, err := value.Object(data)
		if err != nil {
			return "", err
		}
		policy, err := decodeSourcePolicy(repository, raw)
		if err != nil {
			return "", err
		}
		inputs, err := guidanceInputs(ctx, checkout, policy)
		if err != nil {
			return "", err
		}
		return value.MustDigest(inputs), nil
	}
	return "", nil
}

func (l Loader) PrepareCheckoutBatch(ctx context.Context, checkout, id, ask, repository, upstream, pr string, operations []any, reads ...string) (Admission, error) {
	a, err := l.PrepareBatchForPR(id, ask, repository, upstream, pr, operations, reads...)
	if err != nil {
		return Admission{}, err
	}
	a.Batch.Guidance, err = a.Batch.instructionFingerprint(ctx, repository, checkout)
	if err != nil {
		return Admission{}, err
	}
	return a, nil
}
