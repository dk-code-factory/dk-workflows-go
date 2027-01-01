package workflow

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var decisionAnchor = regexp.MustCompile(`^#(issuecomment-|discussion_r|pullrequestreview-)[1-9][0-9]*$`)

func decisionDiscussion(ctx context.Context, api github.API, p github.Pull) (value.Map, error) {
	c, err := github.Conversation(ctx, api, p)
	if err != nil {
		return nil, err
	}
	c["threads"], err = github.Threads(ctx, api, p)
	return c, err
}

// Build the public text from explicitly selected entries only. Rebuild it at
// dispatch from the same entries and the original public discussion.
func decisionEdit(p github.Pull, discussion, edit value.Map) (value.Map, error) {
	heading := value.String(edit["heading"])
	rewrite, ok := edit["rewrite"].(bool)
	entries := value.List(edit["entries"])
	if len(edit) != 4 || !ok || len(entries) == 0 || edit["discussion"] != value.MustDigest(discussion) {
		return nil, errors.New("missing or changed decision publication evidence")
	}
	section, err := decisions.DecisionSection(p.Body, heading)
	if err != nil {
		return nil, err
	}
	items, err := feedbackItems(discussion, nil)
	if err != nil {
		return nil, err
	}
	sources := value.Map{"pr": value.Map{"body": p.Body, "url": p.URL}}
	for _, item := range items {
		sources[value.String(item["id"])] = item
	}
	if err := validateDecisionEntries(entries, sources); err != nil {
		return nil, err
	}
	nl := "\n"
	if strings.Contains(p.Body, "\r\n") {
		nl = "\r\n"
	}
	prefix, suffix := p.Body, ""
	tail := 0
	if section == nil {
		if prefix != "" {
			prefix += nl + nl
		}
		prefix += "## " + heading + nl
	} else {
		end := section.End
		if rewrite {
			end = section.Content
		} else {
			// Do not append under a nested heading, including historical comparisons.
			sections, err := decisions.Sections(p.Body)
			if err != nil {
				return nil, err
			}
			for _, sub := range sections {
				if sub.Start >= section.Content && sub.Start < section.End {
					end = sub.Start
					break
				}
			}

		}
		tail = len(p.Body) - section.End
		prefix, suffix = p.Body[:end], p.Body[section.End:]
		if !rewrite {
			suffix = p.Body[end:]
		}
	}
	if !strings.HasSuffix(prefix, nl) {
		prefix += nl
	}
	prefix += nl
	seen := map[string]bool{}
	var block strings.Builder
	for _, raw := range entries {
		entry := value.Obj(raw)
		if entry["disposition"] != "settled" && entry["disposition"] != "conditional" {
			return nil, errors.New("only settled or conditional agreements can be published")
		}
		text := value.String(entry["choice"]) + " (" + value.String(entry["scope"]) + ")"
		if strings.IndexFunc(text, unicode.IsControl) >= 0 || strings.ContainsAny(text, "<>[]@\\") || seen[text] {
			return nil, errors.New("expected unique single-line public decision text without links, markup or mentions")
		}
		if section != nil && !rewrite && strings.Contains(p.Body[section.Content:section.End], "- "+text+" [source](") {
			return nil, errors.New("decision already recorded")
		}
		seen[text] = true
		block.WriteString("- " + text)
		for _, raw := range value.List(entry["sources"]) {
			id := value.String(value.Obj(raw)["source"])
			url := value.String(value.Obj(sources[id])["url"])
			if id != "pr" && (!strings.HasPrefix(url, p.URL) || !decisionAnchor.MatchString(strings.TrimPrefix(url, p.URL))) {
				return nil, errors.New("decision source is not a public PR reference")
			}
			block.WriteString(" [source](" + url + ")")
		}
		block.WriteString(nl)
	}
	body := prefix + block.String() + nl + suffix
	after, err := decisions.DecisionSection(body, heading)
	if err != nil || after == nil || after.End != len(body)-tail || after.Content > len(prefix) || section != nil && after.Start != section.Start {
		return nil, errors.New("decision edit escapes the selected Markdown section")
	}
	return value.Map{"kind": "edit-pr", "pr": p.URL, "head": p.Head, "base": p.Base, "target": p.BaseTip, "fields": value.Map{"body": body}, "description_context": descriptionContext(p), "decision_edit": edit}, nil
}

func (r *Runtime) checkDecisionEdit(ctx context.Context, p github.Pull, a value.Map) error {
	discussion, err := decisionDiscussion(ctx, r.API, p)
	if err != nil {
		return err
	}
	raw, err := decisionEdit(p, discussion, value.Obj(a["decision_edit"]))
	if err != nil {
		return err
	}
	if !value.Equal(raw["fields"], a["fields"]) || a["description_context"] != raw["description_context"] {
		return errors.New("decision edit differs from bounded proposal")
	}
	return nil
}
