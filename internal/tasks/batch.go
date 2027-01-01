package tasks

import (
	"context"
	"errors"
	"sort"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// StartBatch admits distinct assignments in one manifest replacement.
// Missing recoveries leave the corresponding claims untouched. Incorrect
// explicit recovery IDs or any denial abort the whole admission.
func (s *Store) StartBatch(ctx context.Context, captures []Capture, o StartOptions, recoveries value.Map) (value.Map, error) {
	return s.startBatch(ctx, captures, o, recoveries, nil)
}
func (s *Store) startBatch(ctx context.Context, captures []Capture, o StartOptions, recoveries value.Map, prepared map[string]preparedTask) (value.Map, error) {
	if len(captures) == 0 || o.Recover != "" || o.OnceIdentity != "" || o.Refresh || o.RefreshAttempt != "" {
		return nil, errors.New("batch requires tasks and per-key recovery without controller flags")
	}
	keys := map[string]bool{}
	for _, c := range captures {
		if !value.Equal(c.Subject, s.Subject) || keys[c.Key] || c.Key == "" || value.MustDigest(c.Components) != c.Fingerprint {
			return nil, errors.New("batch requires distinct current tasks for one subject")
		}
		keys[c.Key] = true
	}
	for key, id := range recoveries {
		if !keys[key] || !value.Text(id) {
			return nil, errors.New("batch recovery requires a claim ID for a selected task")
		}
	}
	var reply value.Map
	err := s.transaction(ctx, func(m value.Map) error {
		entries := value.Obj(m["entries"])
		for key, id := range recoveries {
			if value.Obj(value.Obj(entries[key])["claim"])["id"] != id {
				return errors.New("batch recovery id is not active")
			}
		}
		owner, id, err := s.developmentBudgetOwner(m)
		if err != nil {
			return err
		}
		stage := func(original value.Map) error {
			pending := []Capture{}
			retain := func(c Capture) (value.Map, error) {
				pending = append(pending, c)
				return captureRefFor(c), nil
			}
			tasks := []any{}
			for _, c := range captures {
				if err := ctx.Err(); err != nil {
					return err
				}
				options := o
				options.Recover = value.String(recoveries[c.Key])
				charge := func() error {
					if owner != nil {
						return s.stageDevelopmentBudget(m, original, id, c, options)
					}
					return reserve(m, c, options)
				}
				setup, managed := prepared[c.Key]
				entry := value.Obj(entries[c.Key])
				descriptor := setup.descriptor
				if !managed {
					descriptor = value.Obj(entry["managed"])
				}
				if err := s.checkGoverning(ctx, descriptor, c); err != nil {
					return err
				}
				if legacyDescriptor(setup.descriptor) {
					if len(captures) != 1 {
						return errors.New("prepare one whole-problem stage at a time")
					}
					if err := s.admitLegacy(ctx, entries, setup.descriptor, c); err != nil {
						return err
					}
				} else if taskKind(setup.descriptor) == "assessed-alternatives" {
					if len(captures) != 1 {
						return errors.New("prepare one assessed stage at a time")
					}
					if err := s.admitAssessed(ctx, entries, c, setup.descriptor); err != nil {
						return err
					}
				} else if alternativeKind(value.Obj(entry["managed"])) != "" {
					return errors.New("use managed preparation for assessed tasks")
				}
				if managed {
					if err := s.prepareDefinition(entry, setup); err != nil {
						return err
					}
				}
				row, err := s.stageStart(m, c, options, charge, retain)
				if err != nil {
					return err
				}
				row["key"], row["task"] = c.Key, value.Obj(c.Components["task"])["id"]
				if managed {
					if row["action"] != "recover_required" {
						value.Obj(entries[c.Key])["managed"] = setup.descriptor
						row["assignment"] = setup.assignment
						row["checklist"] = c.TaskContract
					}
					if row["action"] == "invoke" {
						if alternativeKind(descriptor) != "" && descriptor["stage"] == "selection" {
							controller, ok := ctx.Value(assessedControllerKey{}).(AssessedController)
							if !ok {
								return errors.New("selection controller required")
							}
							reports, err := s.alternativeReports(ctx, entries, descriptor, c)
							if err != nil {
								return err
							}
							row["alternatives_scores"], err = controller.SelectionScores(c, reports)
							if err != nil {
								return err
							}
						}
						required, err := NativeRequired(c.Components)
						if err != nil {
							return err
						}
						if required {
							binding, err := NativeBinding(c.Components, value.Obj(row["claim"]))
							if err != nil {
								return err
							}
							row["native"] = value.Map{"binding": binding, "requirements": c.Components["native_review"]}
						}
					}
				}
				tasks = append(tasks, row)
			}
			for _, c := range pending {
				if _, err := s.retainCapture(c); err != nil {
					return err
				}
			}
			active := []string{}
			for key, raw := range entries {
				if value.Obj(raw)["claim"] != nil {
					active = append(active, key)
				}
			}
			sort.Strings(active)
			unfinished := []any{}
			for _, key := range active {
				unfinished = append(unfinished, value.Obj(entries[key])["claim"])
			}
			reply = value.Map{"tasks": tasks, "unfinished": unfinished, "manifest": s.Manifest()}
			return nil
		}
		if owner == nil {
			return stage(nil)
		}
		return owner.transaction(ctx, stage)
	})
	if err != nil {
		return nil, err
	}
	return reply, nil
}
