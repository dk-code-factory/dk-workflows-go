package tasks

import (
	"errors"
	"path/filepath"
	"strings"
	"time"
)

// AdmissionScope is routing evidence for a plugin preparation whose accepted
// envelope may not yet exist. It grants no execution or recovery authority.
type AdmissionScope struct {
	Version      int       `json:"version"`
	ID           string    `json:"id"`
	Directory    string    `json:"directory"`
	Skill        string    `json:"skill"`
	InputDigest  string    `json:"input_digest"`
	AdmissionKey string    `json:"admission_key,omitempty"`
	Created      time.Time `json:"created"`
}

func (s AdmissionScope) Validate(id, checkout string) error {
	if s.Version != 1 || !workflowID.MatchString(s.ID) || s.ID != id || !filepath.IsAbs(s.Directory) || (checkout != "" && s.Directory != checkout) || s.Skill == "" || !workflowHash.MatchString(s.InputDigest) || s.Created.IsZero() || len(s.AdmissionKey) > 128 || strings.ContainsAny(s.AdmissionKey, "\x00\r\n") {
		return errors.New("damaged or newer plugin admission scope; preserve retained evidence")
	}
	return nil
}
