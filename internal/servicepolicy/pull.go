package servicepolicy

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Delegation struct {
	Author int
	Branch string
}

func delegations(raw value.Map) (map[string]Delegation, error) {
	out := map[string]Delegation{}
	for k, v := range raw {
		n, err := strconv.Atoi(k)
		m := value.Obj(v)
		d := Delegation{value.Int(m["author"]), value.String(m["branch"])}
		if err != nil || n <= 0 || strconv.Itoa(n) != k || len(m) != 2 || d.Author <= 0 || !value.Equal(d.Author, m["author"]) || !value.Text(d.Branch) {
			return nil, errors.New("delegation requires exact PR number, numeric author and branch")
		}
		out[k] = d
	}
	return out, nil
}

type Pull struct {
	Discussion                                         string `json:",omitempty"`
	Number, Author, Actor                              int
	Repository, Branch, Head, Base, Target, BaseBranch string
}

var pullSHA = regexp.MustCompile("^[0-9a-f]{40}$")

func (g Gate) ForPull(pin Pull) (Gate, error) {
	p, err := g.Current()
	if err != nil {
		return Gate{}, err
	}
	if pin.Number <= 0 || pin.Author <= 0 || pin.Actor <= 0 || !value.Text(pin.Branch) || !value.Text(pin.BaseBranch) || !valid(strings.ToLower(pin.Repository)) || !pullSHA.MatchString(pin.Head) || !pullSHA.MatchString(pin.Base) || !pullSHA.MatchString(pin.Target) {
		return Gate{}, errors.New("invalid PR admission evidence")
	}
	same := strings.EqualFold("github.com/"+pin.Repository, g.repo)
	d, delegated := p.Delegations[strconv.Itoa(pin.Number)]
	if delegated && (!same || pin.Author != d.Author || pin.Branch != d.Branch) {
		return Gate{}, errors.New("PR delegation no longer matches")
	}
	g.event = "incoming_prs"
	if same && (pin.Actor == pin.Author || delegated) {
		if pin.Branch == pin.BaseBranch {
			return Gate{}, errors.New("PR targets its own branch")
		}
		g.event = "owned_prs"
	}
	g.pull = pin
	g.sourceHash = value.MustDigest(pin)
	return g, nil
}

func (g Gate) Pull() Pull      { return g.pull }
func (g Gate) Incoming() bool  { return g.event == "incoming_prs" && g.pull.Number > 0 }
func (g Gate) PullURL() string { return fmt.Sprintf("https://%s/pull/%d", g.repo, g.pull.Number) }
