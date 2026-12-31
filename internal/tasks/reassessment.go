package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const reassessmentOption = "alternatives_reassessment"

func fixStage(c Capture) string {
	options := value.Obj(c.Components["options"])
	alternatives := value.Obj(options["alternatives"])
	stage := value.String(alternatives["stage"])
	switch stage {
	case "assessment", "comparison", "selection", "alignment":
	default:
		return ""
	}
	if alternatives["owner"] != "dk-workflows:dk-pr-fix" || value.Obj(c.Components["task"])["id"] != "alternatives-"+stage+"-fix-review" {
		return ""
	}
	return stage
}

func reassessmentRecord(components value.Map) value.Map {
	return value.Obj(value.Obj(components["options"])[reassessmentOption])
}

// PrepareReassessment binds one direct user instruction to the current
// inputs and retained result. Start verifies the binding again under lock.
func (s *Store) PrepareReassessment(ctx context.Context, spec, authorization value.Map) (value.Map, error) {
	if spec == nil || !value.Text(authorization["request_id"]) || !value.Text(authorization["authorization"]) || !value.Text(authorization["source"]) {
		return nil, errors.New("original request id, exact authorization and source required")
	}
	source, err := filepath.Abs(value.String(authorization["source"]))
	if err != nil {
		return nil, err
	}
	next := value.Clone(spec).(value.Map)
	options, inputs := value.Obj(next["options"]), value.Obj(next["inputs"])
	if inputs == nil || options == nil || options[reassessmentOption] != nil {
		return nil, errors.New("rebuild the initial fix assignment before requesting reassessment")
	}
	inputs[reassessmentOption] = source
	c, err := CaptureSpec(ctx, next)
	if err != nil {
		return nil, err
	}
	if !value.Equal(c.Subject, s.Subject) || fixStage(c) == "" {
		return nil, errors.New("reassessment requires one initial fix alternatives stage")
	}
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	entry := value.Obj(value.Obj(m["entries"])[c.Key])
	request := value.Map{"id": authorization["request_id"], "source": source}
	prior := reassessmentRecord(value.Obj(entry["components"]))
	record := value.Map{"request": request, "key": c.Key, "fingerprint": c.Fingerprint, "original_result": value.Obj(entry["result"])["hash"]}
	if value.Obj(prior["request"])["id"] == request["id"] {
		if !value.Equal(prior["request"], request) {
			return nil, errors.New("original request source changed")
		}
		record = prior
	} else {
		record["binding"] = value.MustDigest(record)
	}
	options[reassessmentOption] = record
	c, err = CaptureSpec(ctx, next)
	if err != nil {
		return nil, err
	}
	instruction, err := s.validateReassessment(entry, c)
	if err != nil {
		return nil, err
	}
	if instruction != authorization["authorization"] {
		return nil, errors.New("authorization differs from direct user request")
	}
	return next, nil
}

func (s *Store) validateReassessment(entry value.Map, c Capture) (string, error) {
	raw, present := value.Obj(c.Components["options"])[reassessmentOption]
	previous := value.Obj(entry["components"])
	prior := reassessmentRecord(previous)
	if !present {
		if _, exists := value.Obj(previous["options"])[reassessmentOption]; exists || value.Obj(entry["managed"])["reassessment"] != nil {
			return "", errors.New("retained reassessment requires its original authorization")
		}
		return "", nil
	}
	record := value.Obj(raw)
	request := value.Obj(record["request"])
	if fixStage(c) == "" || len(record) != 5 || len(request) != 2 || !value.Text(request["id"]) || !value.Text(request["source"]) || record["key"] != c.Key || !workflowHash.MatchString(value.String(record["original_result"])) {
		return "", errors.New("invalid reassessment authorization")
	}
	unsigned := value.Clone(record).(value.Map)
	delete(unsigned, "binding")
	components := value.Clone(c.Components).(value.Map)
	delete(value.Obj(components["options"]), reassessmentOption)
	if record["binding"] != value.MustDigest(unsigned) || record["fingerprint"] != value.MustDigest(components) || c.Fingerprint != value.MustDigest(c.Components) {
		return "", errors.New("reassessment authorization or governing inputs changed")
	}
	source := value.String(request["source"])
	evidence := value.Obj(value.Obj(c.Components["inputs"])[reassessmentOption])
	if !filepath.IsAbs(source) || evidence["kind"] != "file" {
		return "", errors.New("direct request artifact required")
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return "", err
	}
	artifact, err := value.Object(data)
	if err != nil || evidence["sha256"] != value.Hash(data) || artifact["id"] != request["id"] || !value.Text(artifact["instruction"]) || !value.Text(artifact["source"]) || artifact["skill"] != "dk-workflows:dk-pr-review-alternatives" || artifact["origin"] != "user" {
		return "", errors.New("direct user request is missing or changed")
	}
	saved, err := s.Saved(entry)
	if err != nil {
		return "", err
	}
	if value.Equal(prior, record) {
		if value.MustDigest(previous) != c.Fingerprint {
			return "", errors.New("retained reassessment inputs changed")
		}
		if err := s.verifyReassessmentHistory(entry, record); err != nil {
			return "", err
		}
	} else {
		if entry["claim"] != nil || entry["invalidated"] != nil || record["original_result"] != value.Obj(entry["result"])["hash"] || fixStage(Capture{Components: previous}) != fixStage(c) {
			return "", errors.New("reassessment requires the original completed stage")
		}
		if saved["status"] != "complete" {
			if prior == nil {
				return "", errors.New("missing completed original stage")
			}
			if err := s.verifyReassessmentHistory(entry, prior); err != nil {
				return "", err
			}
		}
		for _, raw := range value.List(entry["attempts"]) {
			if value.Obj(raw)["reassessment_request"] == request["id"] {
				return "", errors.New("reassessment request superseded")
			}
		}
	}
	return value.String(artifact["instruction"]), nil
}

func (s *Store) guardReassessment(entry value.Map, c Capture, o StartOptions) error {
	if _, err := s.validateReassessment(entry, c); err != nil {
		return err
	}
	record := reassessmentRecord(c.Components)
	previous := value.Obj(entry["components"])
	stage := fixStage(Capture{Components: previous})
	if record == nil && stage == "" {
		return nil
	}
	if record != nil {
		if o.CIRepair || o.CIRerun || o.Refresh || o.OnceIdentity != "" {
			return errors.New("reassessment requires review allowance")
		}
		attempts := value.List(entry["attempts"])
		for i := len(attempts) - 1; i >= 0; i-- {
			if run := value.String(value.Obj(attempts[i])["run"]); run != "" {
				if run != o.Run || o.Cycle == "" {
					return errors.New("reassessment requires the original run and explicit review cycle")
				}
				break
			}
		}
	}
	if entry["claim"] != nil || entry["result"] == nil {
		return nil
	}
	saved, err := s.Saved(entry)
	if err != nil {
		return err
	}
	if saved["status"] != "complete" {
		return nil
	}
	if record != nil && !value.Equal(record, reassessmentRecord(previous)) {
		return nil
	}
	report := value.Obj(saved["normalized"])
	if stage == "selection" && report["choice"] == nil || stage == "alignment" && report["alignment"] == "uncertain" {
		return nil
	}
	if saved["fingerprint"] != c.Fingerprint || o.Fresh || !c.Cacheable || saved["cacheable"] != true || entry["invalidated"] != nil {
		return errors.New("completed initial alternatives stage requires explicit reassessment")
	}
	return nil
}

// A failed reassessment can be superseded, but the original completed
// evidence and the result named by the request must both still exist.
func (s *Store) verifyReassessmentHistory(entry, record value.Map) error {
	requestID := value.Obj(record["request"])["id"]
	attempts := value.List(entry["attempts"])
	i := len(attempts) - 1
	for i >= 0 && value.Obj(attempts[i])["reassessment_request"] == requestID {
		i--
	}
	if i == len(attempts)-1 {
		return errors.New("missing reassessment attempt")
	}
	matched := false
	for ; i >= 0; i-- {
		attempt := value.Obj(attempts[i])
		file := value.String(attempt["result"])
		if file == "" {
			continue
		}
		hash := strings.TrimSuffix(file, ".json")
		if !matched && hash != record["original_result"] {
			return errors.New("original reassessment result changed")
		}
		matched = true
		ref := value.Map{"hash": hash, "file": file, "fingerprint": attempt["fingerprint"]}
		saved, err := s.Saved(value.Map{"key": entry["key"], "result": ref})
		if err != nil || saved["claim"] != attempt["id"] || saved["status"] != attempt["status"] {
			return errors.New("damaged reassessment history")
		}
		if saved["status"] == "complete" {
			return nil
		}
	}
	return errors.New("missing original completed reassessment evidence")
}
