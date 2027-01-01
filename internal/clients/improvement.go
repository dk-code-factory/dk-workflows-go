package clients

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Candidates identify discrepancies in evidence, never a missing behavior.
// Only a documented feature with source evidence can progress to testing.
func Candidates(matrix value.Map, repo string) value.Map {
	result := value.Map{}
	for topic, raw := range value.Obj(matrix["topics"]) {
		cells := value.Obj(raw)
		row := value.Obj(cells[repo])
		evidence := value.Obj(row["evidence"])
		if row["state"] != "source_match" || evidence["docs"] == nil || evidence["tests"] != nil {
			continue
		}
		peers := []string{}
		for name, raw := range cells {
			other := value.Obj(raw)
			if other["state"] == "source_match" && value.Obj(other["evidence"])["tests"] != nil {
				peers = append(peers, name)
			}
		}
		if len(peers) == 0 {
			continue
		}
		slices.Sort(peers)
		client := value.Obj(value.Obj(matrix["clients"])[repo])
		note := value.Obj(client["baseline"])
		result[topic] = value.Map{"topic": topic, "revision": client["revision"], "source": evidence["source"], "docs": evidence["docs"], "peers": peers, "design": note, "intentional_difference": note["topic"] == topic, "recommendation": "Check existing coverage including SDK and integration tests. Add a focused regression test only if a real gap is verified. Preserve client-specific behavior."}
	}
	return result
}

func Related(topic string, rows []any, branches []any) ([]string, error) {
	pattern, ok := topics[topic]
	if !ok {
		return nil, errors.New("unknown comparison topic")
	}
	re := regexp.MustCompile("(?i)" + pattern)
	matches := []string{}
	for _, raw := range rows {
		row := value.Obj(raw)
		if !value.Text(row["title"]) || !value.Text(row["html_url"]) || row["state"] != "open" && row["state"] != "closed" {
			return nil, errors.New("incomplete issue or PR inventory")
		}
		text := value.String(row["title"]) + " " + value.String(row["body"])
		if strings.Contains(strings.ToLower(text), "[coverage/"+topic+"]") || row["state"] == "open" && (re.MatchString(text) || strings.Contains(strings.ToLower(text), topic)) {
			matches = append(matches, value.String(row["html_url"]))
		}
	}
	for _, raw := range branches {
		name := value.String(value.Obj(raw)["name"])
		if !value.Text(name) {
			return nil, errors.New("incomplete active branch inventory")
		}
		if re.MatchString(name) || strings.Contains(strings.ToLower(name), topic) {
			matches = append(matches, "branch "+name)
		}
	}
	slices.Sort(matches)
	return matches, nil
}
