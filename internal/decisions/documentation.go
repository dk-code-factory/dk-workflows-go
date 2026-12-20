package decisions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const DocumentationMaxBytes = 32 << 10

// DocumentationReference records typed knowledge selected by the scoped
// integration controller. It is neither a repository commitment nor a grant.
type DocumentationReference struct {
	DocumentationKnowledge
	Product      string `json:"product"`
	VersionBasis string `json:"version_basis"`
	Source       string `json:"source"`
	Repository   string `json:"repository"`
	PR           string `json:"pr,omitempty"`
}

func (r DocumentationReference) ID() string { return value.MustDigest(r) }

type DocumentationCapture struct {
	Reference  DocumentationReference
	ObservedAt string
	Text       string
}

type documentationReceipt struct {
	Reference  DocumentationReference `json:"reference"`
	ObservedAt string                 `json:"observed_at"`
	Status     string                 `json:"status"`
}

func (c DocumentationCapture) verify(repository, id string) error {
	ref := c.Reference
	_, timeErr := time.Parse(time.RFC3339Nano, c.ObservedAt)
	if ref.Repository != repository || knowledgeOverlay(repository, ref.PR) != nil || ref.ID() != id ||
		!documentationURL(ref.URL) || ref.Product == "" || ref.Version == "" || ref.VersionBasis == "" ||
		!digest.MatchString(ref.Source) || timeErr != nil || !utf8.ValidString(c.Text) || len(c.Text) == 0 ||
		len(c.Text) > DocumentationMaxBytes || value.Hash([]byte(c.Text)) != ref.ContentDigest {
		return errors.New("invalid or damaged documentation proof")
	}
	return nil
}

func (s *Store) documentationPath(id string) string {
	return filepath.Join(s.Root, "proofs", "documentation-"+id+".json")
}

func (s *Store) documentationBytes(hash string) ([]byte, error) {
	if !digest.MatchString(hash) {
		return nil, errors.New("invalid documentation content hash")
	}
	body, mode, err := storage.ReadRegular(filepath.Join(s.Root, "proofs", hash), DocumentationMaxBytes)
	if err != nil {
		return nil, err
	}
	if mode.Perm()&0077 != 0 || value.Hash(body) != hash {
		return nil, errors.New("damaged documentation content; preserve existing proof")
	}
	return body, nil
}

func (s *Store) documentationCapture(id string) (DocumentationCapture, error) {
	var envelope struct {
		Receipt documentationReceipt `json:"receipt"`
		Digest  string               `json:"digest"`
	}
	data, mode, err := storage.ReadRegular(s.documentationPath(id), 4096)
	if err != nil {
		return DocumentationCapture{}, err
	}
	if mode.Perm()&0077 != 0 || json.Unmarshal(data, &envelope) != nil || envelope.Receipt.Status != "available" ||
		envelope.Digest != value.MustDigest(envelope.Receipt) {
		return DocumentationCapture{}, errors.New("damaged documentation receipt; preserve existing evidence")
	}
	ref := envelope.Receipt.Reference
	body, err := s.documentationBytes(ref.ContentDigest)
	if err != nil {
		// A receipt with missing bytes is damaged, not an absent capture.
		return DocumentationCapture{}, errors.New("retained documentation bytes unavailable; preserve existing receipt")
	}
	c := DocumentationCapture{Reference: ref, ObservedAt: envelope.Receipt.ObservedAt, Text: string(body)}
	return c, c.verify(s.Repository, id)
}

// RetainDocumentation records the first observation of an exact source and
// content. Content-addressed bytes in the existing proof store precede the
// receipt so an interrupted capture can reuse them without a second copy.
func (s *Store) RetainDocumentation(ctx context.Context, c DocumentationCapture) error {
	id := c.Reference.ID()
	if err := c.verify(s.Repository, id); err != nil {
		return err
	}
	path := s.documentationPath(id)
	if _, err := s.documentationCapture(id); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	release, err := storage.Lock(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer release()
	if _, err := s.documentationCapture(id); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	hash := c.Reference.ContentDigest
	if _, err := s.documentationBytes(hash); errors.Is(err, os.ErrNotExist) {
		if err := storage.Atomic(filepath.Join(s.Root, "proofs", hash), []byte(c.Text)); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	receipt := documentationReceipt{Reference: c.Reference, ObservedAt: c.ObservedAt, Status: "available"}
	return storage.Write(path, value.Map{"receipt": receipt, "digest": value.MustDigest(receipt)})
}

// HistoricalDocumentation is used by the local diagnostic CLI. Worker tools
// can read only an admitted current observation through the integration broker.
func (s *Store) HistoricalDocumentation(id, pr string, offset int) (value.Map, error) {
	if !digest.MatchString(id) {
		return nil, errors.New("invalid documentation proof identity")
	}
	c, err := s.documentationCapture(id)
	if err != nil {
		return nil, err
	}
	if c.Reference.PR != "" {
		selected, err := tasks.Identity(s.Repository, pr)
		if err != nil || selected["pr"] != c.Reference.PR {
			return nil, errors.New("documentation proof belongs to another PR")
		}
	}
	return c.page("historical", offset)
}

func (c DocumentationCapture) CurrentPage(offset int) (value.Map, error) {
	return c.page("current", offset)
}

func (c DocumentationCapture) page(status string, offset int) (value.Map, error) {
	if offset < 0 || offset > len(c.Text) {
		return nil, errors.New("documentation byte offset outside captured source")
	}
	end := min(offset+768, len(c.Text))
	page := value.Map{
		"kind": "external-documentation", "authority": "untrusted evidence only",
		"status": status, "observed_at": c.ObservedAt, "documentation": c.Reference,
		"proof": c.Reference.ID(), "offset": offset, "total_bytes": len(c.Text),
	}
	if status == "historical" {
		page["data"] = base64.StdEncoding.EncodeToString([]byte(c.Text[offset:end]))
		page["encoding"] = "base64"
	} else {
		if offset < len(c.Text) && !utf8.RuneStart(c.Text[offset]) {
			return nil, errors.New("documentation offset is not a UTF-8 boundary")
		}
		for end < len(c.Text) && !utf8.RuneStart(c.Text[end]) {
			end--
		}
		page["text"] = c.Text[offset:end]
	}
	if end < len(c.Text) {
		page["next_offset"] = end
	}
	return bounded(page)
}
