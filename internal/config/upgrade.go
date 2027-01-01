package config

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// UpgradeContext is resolved by the controller. Origin is the observed checkout
// identity, independently of any repository selected by a PR or CLI flag.
type UpgradeContext struct {
	Checkout, Repository, Upstream, PR, Origin, HeadRepository string
}

type upgradeSession struct {
	Loader
	UpgradeContext
	target int
}

// Upgrade takes its layout only from the supported build. A caller cannot
// trigger a migration by naming a newer target in the request.
func (l Loader) Upgrade(ctx context.Context, owner UpgradeContext, input value.Map) (value.Map, error) {
	return (upgradeSession{l, owner, configlayout.Revision}).run(ctx, input)
}

func upgradeID() string {
	var bytes [16]byte
	rand.Read(bytes[:])
	return hex.EncodeToString(bytes[:])
}

func (u upgradeSession) contextValue() value.Map {
	return value.Map{"checkout": u.Checkout, "repository": u.Repository, "upstream": u.Upstream, "pr": u.PR}
}

func (u upgradeSession) identity() (string, error) {
	dir, err := storage.DirectoryIdentity(u.Checkout)
	if err != nil {
		return "", err
	}
	if u.Repository == "" || u.Origin == "" || sourceIdentity(u.Origin) != sourceIdentity(u.Repository) {
		return "", errors.New("upgrade requires the owning checkout and its observed repository identity")
	}
	return value.MustDigest([]string{dir, u.Origin}), nil
}

// A fork PR selects base CI settings. All other repository stores belong
// to the independently observed checkout.
func domainOwner(domain, repository, pr string) string {
	if domain == "ci-exceptions" && pr != "" {
		base, _, _ := partitionIdentity(pr)
		return base
	}
	return repository
}

func (u upgradeSession) scopes() []string {
	repository := sourceIdentity(u.Repository)
	scopes := []string{"user", "repo:" + repository, "domain:" + repository, "ci:" + domainOwner("ci-exceptions", repository, u.PR)}
	if u.PR != "" {
		scopes = append(scopes, "pr:"+u.PR)
	}
	return scopes
}

func (u upgradeSession) check(ctx context.Context, h configlayout.History) (value.Map, error) {
	for _, row := range h.Records {
		if _, ok := row["go_upgrade"]; ok {
			if err := configlayout.VerifyUpgrade(row); err != nil {
				return nil, err
			}
		}
	}
	if h.Active != "" {
		return value.Map{"status": "waiting", "id": h.Active, "reference": filepath.Join(h.Directory, h.Active+".json")}, nil
	}
	ready := value.Map{"status": "ready", "layout_revision": u.target}
	if u.target == configlayout.Baseline {
		return ready, nil
	}
	if u.PR != "" {
		if _, err := u.identity(); err != nil {
			return nil, err
		}
	}
	required, err := h.Missing(ctx, u.target, u.scopes())
	if err != nil {
		return nil, err
	}
	if len(required) == 0 {
		return ready, nil
	}
	identity, err := u.identity()
	if err != nil {
		return nil, err
	}
	for id, row := range h.Records {
		if row["status"] == "applying" {
			return nil, fmt.Errorf("reconcile pending configuration request %s before upgrading", id)
		}
	}
	pending, err := os.ReadDir(filepath.Join(h.Directory, "admissions", "pending"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range pending {
		if strings.HasSuffix(entry.Name(), ".json") {
			return nil, errors.New("reconcile pending configuration batch before upgrading")
		}
	}
	if err = walkAdmissions(h.Directory, func(path string) error {
		admission, err := admissionRecord(path)
		if err != nil {
			return err
		}
		if admission["status"] != "applied" {
			return fmt.Errorf("reconcile pending configuration admission %s before upgrading", admission["id"])
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err = u.upgradeInventory(nil); err != nil {
		return nil, err
	}
	fingerprint, err := u.checkFingerprint(ctx, h, required, identity)
	if err != nil {
		return nil, err
	}
	return value.Map{"status": "upgrade_required", "layout_revision": u.target, "checkout_identity": identity, "scopes": required, "fingerprint": fingerprint}, nil
}

func (u upgradeSession) run(ctx context.Context, input value.Map) (value.Map, error) {
	action := value.String(input["action"])
	if u.PR != "" && u.target > configlayout.Baseline {
		base, _, err := partitionIdentity(u.PR)
		if err != nil || u.HeadRepository == "" || sourceIdentity(u.HeadRepository) != sourceIdentity(u.Repository) {
			return nil, errors.New("upgrade requires verified PR head repository")
		}
		if base != sourceIdentity(u.Repository) && base != sourceIdentity(u.Upstream) {
			return nil, errors.New("fork upgrade requires base repository as upstream")
		}
	}
	keys := []string{"action"}
	switch action {
	case "upgrade-check":
	case "upgrade-start":
		keys = append(keys, "fingerprint")
	case "upgrade-ownership", "upgrade-resume", "upgrade-sources":
		keys = append(keys, "id")
	case "upgrade-preferences":
		keys = append(keys, "id", "claim_token", "changes")
	case "upgrade-prepare":
		keys = append(keys, "id", "claim_token", "operations", "assessment", "lineage")
	case "upgrade-apply":
		keys = append(keys, "id", "claim_token")
	case "upgrade-clarify":
		keys = append(keys, "id", "claim_token", "excerpt", "question")
	case "upgrade-bind":
		keys = append(keys, "id", "claim_token", "binding")
	case "upgrade-recover":
		keys = append(keys, "id", "claim_token", "evidence")
	case "upgrade-cancel":
		keys = append(keys, "id", "claim_token", "reason")
	default:
		return nil, errors.New("unsupported configuration upgrade action")
	}
	for k := range input {
		if !slices.Contains(keys, k) {
			return nil, fmt.Errorf("unexpected upgrade field %q", k)
		}
	}
	write := !slices.Contains([]string{"upgrade-check", "upgrade-ownership", "upgrade-sources", "upgrade-resume", "upgrade-preferences"}, action) && (action != "upgrade-start" || u.target > configlayout.Baseline)
	if write {
		root, err := u.Locations.Path("tasks")
		if err != nil {
			return nil, err
		}
		if err = storage.Outside(root, u.Checkout); err != nil {
			return nil, err
		}
	}
	var result value.Map
	err := configlayout.Upgrade(ctx, u.Locations, u.target, write, func(h configlayout.History) error {
		if action == "upgrade-check" || action == "upgrade-start" {
			status, err := u.check(ctx, h)
			if err != nil {
				return err
			}
			if expected, supplied := input["fingerprint"]; supplied && (!value.Text(expected) || status["fingerprint"] != expected) {
				return errors.New("upgrade check changed, inspect current inputs before reserving")
			}
			if action == "upgrade-check" || status["status"] != "upgrade_required" {
				result = status
				return nil
			}
			assignment, err := u.bootstrap()
			if err != nil {
				return err
			}
			id := "cfg-" + upgradeID()
			owner := value.Map{"check_fingerprint": status["fingerprint"], "scopes": status["scopes"], "claim": upgradeID(), "binding": nil, "checkout_identity": status["checkout_identity"]}
			row := value.Map{"id": id, "go_upgrade": 1, "layout_revision": u.target, "status": "open", "context": u.contextValue(), "clarifications": []any{}, "upgrade": owner}
			if err = saveUpgrade(ctx, h.Directory, row, "reserve"); err != nil {
				return err
			}
			result = reservation(row, assignment)
			result["fingerprint"] = owner["check_fingerprint"]
			return nil
		}
		id := value.String(input["id"])
		row := h.Records[id]
		completed := row["status"] == "applied" && (action == "upgrade-apply" || action == "upgrade-resume")
		if id == "" || id != h.Active && !completed || !value.Equal(row["go_upgrade"], 1) || !value.Equal(row["context"], u.contextValue()) || !value.Equal(row["layout_revision"], u.target) {
			return errors.New("active Go upgrade in its original context required")
		}
		if err := configlayout.VerifyUpgrade(row); err != nil {
			return err
		}
		owner := value.Obj(row["upgrade"])
		if action == "upgrade-ownership" {
			result = value.Map{"id": id, "binding": owner["binding"], "claim_token": owner["claim"], "status": row["status"]}
			return nil
		}
		if action == "upgrade-resume" {
			result = value.Map{"id": id, "status": row["status"], "progress": row["progress"], "questions": value.Obj(row["assessment"])["unresolved"]}
			if completed {
				result["receipt"] = row["receipt"]
				return nil
			}
			if owner["binding"] == nil {
				result["action"] = "reserved"
			} else {
				result["action"] = "reconcile_native"
			}
			if row["status"] == "prepared" || row["status"] == "applying" {
				result["admission"] = "reusable"
				identity, err := u.identity()
				if _, checkErr := u.reusable(ctx, h, row); checkErr != nil || err != nil || identity != owner["checkout_identity"] {
					result["admission"] = "stale"
				}
			}
			return nil
		}
		if action == "upgrade-sources" {
			identity, err := u.identity()
			if err != nil || identity != owner["checkout_identity"] {
				return errors.New("checkout identity changed during upgrade")
			}
			sources, err := u.sources(ctx, h, nil)
			if err != nil {
				return err
			}
			result = value.Obj(value.Clone(sources))
			return nil
		}
		if !value.Text(input["claim_token"]) || input["claim_token"] != owner["claim"] {
			return errors.New("current upgrade claim token required")
		}
		if completed {
			result = value.Map{"id": id, "status": row["status"], "receipt": row["receipt"]}
			return saveUpgrade(ctx, h.Directory, row, "repair completion receipt")
		}
		if action != "upgrade-cancel" {
			identity, err := u.identity()
			if err != nil || owner["checkout_identity"] != identity {
				return errors.New("checkout identity changed during upgrade")
			}
		}
		switch action {
		case "upgrade-prepare", "upgrade-apply", "upgrade-preferences":
			if !value.Text(owner["binding"]) {
				return errors.New("bind the reserved native agent before assessment or application")
			}
			var err error
			if action == "upgrade-preferences" {
				result, err = u.preferenceProposal(input)
			} else if action == "upgrade-prepare" {
				result, err = u.prepare(ctx, h, row, input)
			} else {
				result, err = u.apply(ctx, h, row, writeDomain)
			}
			return err
		case "upgrade-clarify":
			if !value.Text(input["excerpt"]) {
				return errors.New("original clarification excerpt required")
			}
			entry := value.Map{"excerpt": input["excerpt"]}
			if q, ok := input["question"]; ok {
				if !value.Text(q) {
					return errors.New("invalid upgrade question")
				}
				entry["question"] = q
			}
			row["clarifications"] = append(value.List(row["clarifications"]), entry)
			delete(row, "assessment")
			if row["status"] != "applying" {
				row["status"] = "open"
				for _, key := range []string{"go_admission", "operations", "decisions"} {
					delete(row, key)
				}
				delete(owner, "lineage")
			}
		case "upgrade-bind":
			if !value.Text(input["binding"]) || owner["binding"] != nil && input["binding"] != owner["binding"] {
				return errors.New("invalid or conflicting native upgrade binding")
			}
			owner["binding"] = input["binding"]
		case "upgrade-recover":
			evidence := value.Obj(input["evidence"])
			binding, present := evidence["binding"]
			quiescent := binding == nil && evidence["state"] == "not_started" || binding != nil && (evidence["state"] == "terminated" || evidence["state"] == "completed")
			if len(evidence) != 3 || !present || binding != owner["binding"] || !value.Text(evidence["reference"]) || !quiescent {
				return errors.New("host evidence must establish that the previous owner cannot act")
			}
			assignment, err := u.bootstrap()
			if err != nil {
				return err
			}
			owner["claim"], owner["binding"], owner["reconciliation"] = upgradeID(), nil, value.Clone(evidence)
			result = reservation(row, assignment)
			result["fingerprint"] = owner["check_fingerprint"]
		case "upgrade-cancel":
			if row["status"] == "applying" || !value.Text(input["reason"]) {
				return errors.New("only unwritten upgrades may be cancelled with a reason")
			}
			row["status"], row["cancellation"] = "cancelled", input["reason"]
		}
		if result == nil {
			result = value.Map{"id": id, "status": row["status"], "binding": owner["binding"]}
		}
		return saveUpgrade(ctx, h.Directory, row, action)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func reservation(row, behavior value.Map) value.Map {
	return value.Map{"id": row["id"], "status": row["status"], "delegation": "reserved", "claim_token": value.Obj(row["upgrade"])["claim"], "handoff": value.Map{"request_id": row["id"], "responsibility": "configuration-only", "behavior": behavior, "evidence_sections": []string{"sources", "context", "operations", "assessment", "progress"}}}
}

// Resolve only the configuration agent. Unrelated obsolete skill options
// cannot be prerequisites for preparing their own migration.
func (u upgradeSession) bootstrap() (value.Map, error) {
	const skill = "dk-workflows:dk-config"
	role := DefaultRole(skill)
	roles, err := Roles(skill)
	if err != nil {
		return nil, err
	}
	prompt, err := workflows.Assets.ReadFile(roles[role])
	if err != nil {
		return nil, err
	}
	fields := value.Map{}
	controls := value.Map{}
	instructions := []any{}
	for _, scope := range unique([]string{"", u.Upstream, u.Repository}) {
		path, err := u.ScopePath(scope)
		if err != nil {
			return nil, err
		}
		if err = storage.Outside(path, u.Checkout); err != nil {
			return nil, err
		}
		raw, err := rawScope(path)
		if err != nil {
			return nil, err
		}
		defaults := value.Obj(raw["skill_defaults"])
		if _, ok := raw["skill_defaults"]; ok && defaults == nil {
			return nil, errors.New("ambiguous configuration bootstrap")
		}
		saved, ok := defaults[skill]
		if !ok {
			continue
		}
		entry := value.Obj(saved)
		if entry == nil {
			return nil, errors.New("invalid saved configuration agent")
		}
		if err = validateScope(value.Map{"skill_defaults": value.Map{skill: entry}}); err != nil {
			return nil, err
		}
		if text := value.String(entry["instructions"]); text != "" {
			instructions = []any{text}
		}
		controls = value.Merge(controls, value.Obj(entry["agent"]))
		fields = value.Merge(fields, value.Obj(value.Obj(entry["behavior"])[role]))
	}
	effective := string(prompt)
	if fields["override"] != nil {
		effective = value.String(fields["override"])
	}
	if fields["append"] != nil {
		effective += "\n\n" + value.String(fields["append"])
	}
	return value.Map{"skill": skill, "role": role, "effective": effective, "agent": controls, "additional_instructions": instructions}, nil
}
