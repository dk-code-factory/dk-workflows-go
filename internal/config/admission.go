package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Admission is an exact, sourced operation. Request is the original instruction,
// not an interpretation supplied by an executing model. ID is stable on retry.
type Admission struct {
	Review   *ConfigurationReview `json:"review,omitempty"`
	ID       string               `json:"id"`
	Scope    string               `json:"scope"`
	Domain   string               `json:"domain"`
	Expected string               `json:"expected"`
	Patch    value.Map            `json:"patch"`
	Reset    *SkillReset          `json:"reset,omitempty"`
	Batch    *DomainBatch         `json:"batch,omitempty"`
	Request  string               `json:"request"`
	Source   string               `json:"source"`
	Quote    string               `json:"quote"`
}

// DecodeAdmission rejects ignored fields at CLI and workflow boundaries.
func DecodeAdmission(raw any) (Admission, error) {
	var a Admission
	b, err := json.Marshal(raw)
	if err != nil {
		return a, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	d.DisallowUnknownFields()
	if err = d.Decode(&a); err != nil {
		return a, err
	}
	if d.Decode(new(any)) != io.EOF {
		return a, errors.New("extra configuration admission data")
	}
	return a, nil
}

var admissionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func (l Loader) admissionPath(scope, domain string) (string, error) {
	if domain == "settings" {
		return l.ScopePath(scope)
	}
	if domain != "instruction-sources" || scope == "" {
		return "", errors.New("admission domain requires settings or repository instruction-sources")
	}
	root, err := l.Locations.Path("config")
	return filepath.Join(root, "repositories", value.Hash([]byte(sourceIdentity(scope)))[:24]+"-instructions.json"), err
}

func rawScope(path string) (value.Map, error) {
	raw, err := storage.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		return value.Map{}, nil
	}
	return raw, err
}

func validateScope(raw value.Map) error {
	normalized, err := normalizeConfiguration(raw)
	if err != nil {
		return err
	}
	if err = ValidateSchema("schemas/config.schema.json", normalized); err != nil {
		return err
	}
	for skill, item := range value.Obj(normalized["skill_defaults"]) {
		options := value.Obj(value.Obj(item)["options"])
		if options == nil {
			options = value.Map{}
		}
		if err = ValidateOptions(skill, options); err != nil {
			return err
		}
		if behavior := value.Obj(value.Obj(item)["behavior"]); behavior != nil {
			if err = validateBehavior(skill, behavior); err != nil {
				return err
			}
		}
	}
	if rawValidation, ok := normalized["validation"]; ok {
		if _, err = DecodeValidation(rawValidation); err != nil {
			return err
		}
	}
	if ext, ok := value.Obj(normalized["extensions"])["repository_setup"]; ok {
		if err = validateSetupExtension(ext); err != nil {
			return err
		}
	}
	return nil
}

// Admit records immutable intent before replacement. A lost replacement response
// is reconciled by exact result digest; an unrelated current revision is never reset.
func (l Loader) Admit(ctx context.Context, a Admission) (value.Map, error) {
	return l.admit(ctx, a, storage.Write)
}
func (l Loader) admit(ctx context.Context, a Admission, write func(string, any) error) (value.Map, error) {
	return l.admitScoped(ctx, a, write, nil)
}

// AdmitProposal checks the other governing scopes under the same history
// lock as the target CAS. The journal handles an already-applied target.
func (l Loader) AdmitProposal(ctx context.Context, a Admission, revisions value.Map) (value.Map, error) {
	if a.Domain != "settings" || revisions[a.Scope] != a.Expected {
		return nil, diagnostics.Bind(errors.New("missing configuration proposal revision"), "admission_required")
	}
	return l.admitScoped(ctx, a, storage.Write, revisions)
}

func (l Loader) admitScoped(ctx context.Context, a Admission, write func(string, any) error, revisions value.Map) (value.Map, error) {
	if !admissionID.MatchString(a.ID) || !validationDigest.MatchString(a.Expected) || a.Patch == nil || !value.Text(a.Source) || !value.Text(a.Quote) || !strings.Contains(a.Request, a.Quote) {
		return nil, diagnostics.Bind(errors.New("admission requires stable id, expected raw digest, patch and original sourced request/quote"), "admission_required")
	}
	if a.Reset != nil {
		if a.Domain != "settings" || len(a.Patch) != 0 {
			return nil, errors.New("reset cannot be combined with a patch or another domain")
		}
		if err := a.Reset.validate(); err != nil {
			return nil, err
		}
	}
	if a.Domain == "instruction-sources" {
		if _, err := decodeSourcePolicy(a.Scope, a.Patch); err != nil {
			return nil, err
		}
	}
	requestRawBytes, err := value.Canonical(a)
	if err != nil {
		return nil, err
	}
	requestRaw, err := value.Object(requestRawBytes)
	if err != nil {
		return nil, err
	}
	requestDigest := value.MustDigest(requestRaw)
	path, err := l.admissionPath(a.Scope, a.Domain)
	if err != nil {
		return nil, err
	}
	releaseHistory, err := configlayout.Write(ctx, l.Locations, a.Batch.receiptScopes(a.Scope)...)
	if err != nil {
		return nil, err
	}
	defer releaseHistory()
	root, err := l.Locations.Path("tasks")
	if err != nil {
		return nil, err
	}
	history := filepath.Join(root, "configuration-history", "admissions", value.MustDigest(path), a.ID+".json")
	if a.Batch != nil {
		return l.admitBatch(ctx, a, history, revisions, writeDomain)
	}
	if _, err = l.checkPending([]string{path}, ""); err != nil {
		return nil, err
	}
	for scope, expected := range revisions {
		other, err := l.ScopePath(scope)
		if err != nil {
			return nil, err
		}
		if other == path {
			continue
		}
		raw, err := rawScope(other)
		if err != nil {
			return nil, err
		}
		if value.MustDigest(raw) != expected {
			return nil, errors.New("governing configuration changed since proposal")
		}
	}
	unlock, err := storage.Lock(ctx, path+".lock")
	if err != nil {
		return nil, err
	}
	defer unlock()
	raw, err := rawScope(path)
	if err != nil {
		return nil, err
	}
	intent, err := storage.Read(history)
	if err == nil {
		body := value.Merge(intent, value.Map{})
		delete(body, "intent_digest")
		if len(intent) != 8 || !value.Equal(intent["version"], 1) || intent["request_digest"] != requestDigest || value.MustDigest(intent["request"]) != requestDigest || intent["previous"] != a.Expected || !validationDigest.MatchString(value.String(intent["current"])) || intent["intent_digest"] != value.MustDigest(body) || value.List(intent["preimages"]) == nil {
			return nil, errors.New("admission identity changed or history damaged; retain original intent")
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err = l.verifyReview(a); err != nil {
			return nil, err
		}
		if value.MustDigest(raw) != a.Expected {
			return nil, errors.New("configuration changed since admission was prepared")
		}
		_, statErr := os.Stat(path)
		if a.Domain == "settings" || !errors.Is(statErr, os.ErrNotExist) {
			if err = l.validateAdmission(a.Scope, a.Domain, raw); err != nil {
				return nil, err
			}
		}
		next := admissionNext(a, raw)
		if err = l.validateAdmission(a.Scope, a.Domain, next); err != nil {
			return nil, err
		}
		intent = value.Map{"version": 1, "request": requestRaw, "request_digest": requestDigest, "previous": a.Expected, "current": value.MustDigest(next), "preimages": a.preimages(raw), "path": path}
		intent["intent_digest"] = value.MustDigest(intent)
		if err = write(history, intent); err != nil {
			return nil, err
		}
	} else {
		return nil, err
	}
	if intent["path"] != path {
		return nil, errors.New("admission target changed")
	}
	receiptPath := strings.TrimSuffix(history, ".json") + ".receipt.json"
	receipt, receiptErr := storage.Read(receiptPath)
	if receiptErr == nil {
		if len(receipt) != 3 || !value.Equal(receipt["version"], 1) || receipt["intent_digest"] != intent["intent_digest"] || receipt["current"] != intent["current"] {
			return nil, errors.New("configuration admission receipt damaged; retain history")
		}
		if value.MustDigest(raw) != intent["current"] {
			return nil, errors.New("previously applied configuration changed; historical admission cannot overwrite it")
		}
	} else if !errors.Is(receiptErr, os.ErrNotExist) {
		return nil, receiptErr
	}
	current := value.MustDigest(raw)
	if current == intent["current"] {
		if err = l.validateAdmission(a.Scope, a.Domain, raw); err != nil {
			return nil, err
		}
	} else {
		if current != intent["previous"] {
			return nil, errors.New("current configuration diverged from retained admission; reconcile without overwriting")
		}
		if !value.Equal(intent["preimages"], a.preimages(raw)) {
			return nil, errors.New("retained configuration history no longer matches its preimage")
		}
		next := admissionNext(a, raw)
		if value.MustDigest(next) != intent["current"] {
			return nil, errors.New("retained admission result does not match original operation")
		}
		if err = l.validateAdmission(a.Scope, a.Domain, next); err != nil {
			return nil, err
		}
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		if err = write(path, next); err != nil {
			return nil, err
		}
	}
	observed, err := rawScope(path)
	if err != nil {
		return nil, err
	}
	if value.MustDigest(observed) != intent["current"] {
		return nil, errors.New("configuration changed during admission readback; retain intent and reconcile without overwriting")
	}
	if errors.Is(receiptErr, os.ErrNotExist) {
		if err = write(receiptPath, value.Map{"version": 1, "intent_digest": intent["intent_digest"], "current": intent["current"]}); err != nil {
			return nil, err
		}
	}
	return value.Map{"receipt": receiptPath, "id": a.ID, "path": path, "history": history, "previous": intent["previous"], "current": intent["current"], "source": a.Source, "quote": a.Quote}, nil
}
func (l Loader) validateAdmission(scope, domain string, raw value.Map) error {
	if domain == "settings" {
		return validateScope(raw)
	}
	_, err := decodeSourcePolicy(scope, raw)
	return err
}

// AdmissionHistory is a targeted read. It neither completes a pending intent nor
// creates directories, and leaves old decision preimages in their original place.
func (l Loader) AdmissionHistory(scope, domain, id string) (value.Map, error) {
	if !admissionID.MatchString(id) {
		return nil, fmt.Errorf("invalid admission id")
	}
	path, err := l.admissionPath(scope, domain)
	if err != nil {
		return nil, err
	}
	root, err := l.Locations.Path("tasks")
	if err != nil {
		return nil, err
	}
	return storage.Read(filepath.Join(root, "configuration-history", "admissions", value.MustDigest(path), id+".json"))
}

func (a Admission) preimages(raw value.Map) []any {
	if a.Reset != nil {
		_, before := a.Reset.project(raw)
		return before
	}
	return admissionPreimages(raw, a.Patch, nil)
}

func admissionNext(a Admission, raw value.Map) value.Map {
	if a.Reset != nil {
		next, _ := a.Reset.project(raw)
		return next
	}
	if a.Domain == "instruction-sources" {
		return value.Clone(a.Patch).(value.Map)
	}
	return value.Merge(raw, a.Patch)
}

// Retain only replaced values. Unchanged scoped settings are referenced by their
// revision digest rather than copied to every request's history.
func admissionPreimages(raw, patch value.Map, prefix []string) []any {
	result := []any{}
	keys := []string{}
	for key := range patch {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		old, exists := raw[key]
		next := patch[key]
		path := append(append([]string{}, prefix...), key)
		if value.Equal(old, next) && exists {
			continue
		}
		if value.Obj(old) != nil && value.Obj(next) != nil {
			result = append(result, admissionPreimages(value.Obj(old), value.Obj(next), path)...)
			continue
		}
		row := value.Map{"path": path, "present": exists}
		if exists {
			row["value"] = old
		}
		result = append(result, row)
	}
	return result
}
