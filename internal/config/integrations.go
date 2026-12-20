package config

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const MaxIntegrationRequirements = 16

// IntegrationRequirement selects one read operation already allowed by the
// named connection. A requirement cannot configure a connection or credentials.
type IntegrationRequirement struct {
	Provider   string `json:"provider"`
	Connection string `json:"connection"`
	Operation  string `json:"operation"`
	Scope      string `json:"scope"`
}

const integrationNamePattern = `^[a-z][a-z0-9_-]{0,63}$`
const integrationScopePattern = `^[A-Za-z0-9][A-Za-z0-9_.-]*(/[A-Za-z0-9][A-Za-z0-9_.-]*)?(#[1-9][0-9]*)?$`

var integrationName = regexp.MustCompile(integrationNamePattern)
var integrationScope = regexp.MustCompile(integrationScopePattern)

func (r IntegrationRequirement) Validate() error {
	switch r.Provider {
	case "github", "jira", "plugin", "mcp":
	case "documentation":
		if r.Operation != "reference" {
			return errors.New("documentation requires the reference operation")
		}
	default:
		return errors.New("unsupported integration provider")
	}
	if !integrationName.MatchString(r.Connection) || !integrationName.MatchString(r.Operation) || len(r.Scope) > 200 || !integrationScope.MatchString(r.Scope) {
		return errors.New("invalid integration connection, read operation or scope")
	}
	return nil
}

func ValidateIntegrationRequirements(requirements []IntegrationRequirement) error {
	if len(requirements) > MaxIntegrationRequirements {
		return errors.New("too many integration requirements")
	}
	seen := map[IntegrationRequirement]bool{}
	for i, req := range requirements {
		if err := req.Validate(); err != nil {
			return fmt.Errorf("integration requirement %d: %w", i+1, err)
		}
		if seen[req] {
			return errors.New("duplicate integration requirement")
		}
		seen[req] = true
	}
	return nil
}

func IntegrationRequirementSchema() value.Map {
	name := value.Map{"type": "string", "pattern": integrationNamePattern}
	return value.Map{
		"type": "array", "maxItems": MaxIntegrationRequirements, "uniqueItems": true,
		"items": value.Map{
			"type": "object", "additionalProperties": false,
			"required": []any{"provider", "connection", "operation", "scope"},
			"properties": value.Map{
				"provider":   value.Map{"enum": []any{"github", "jira", "plugin", "mcp", "documentation"}},
				"connection": name,
				"operation":  name,
				"scope":      value.Map{"type": "string", "pattern": integrationScopePattern, "maxLength": 200},
			},
		},
	}
}
