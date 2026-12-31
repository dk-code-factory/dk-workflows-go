package servicepolicy

import "context"

// Installation is a process-local capability supplied only by the service.
// Neither the credential nor the operator's key path enters the job record.
type Installation interface {
	IdentityDigest() string
	GitEnvironment(context.Context, string, bool) ([]string, error)
}

func (g Gate) WithInstallation(i Installation) Gate { g.installation = i; return g }
func (g Gate) Installation() Installation           { return g.installation }
