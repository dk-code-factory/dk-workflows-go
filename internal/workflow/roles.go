package workflow

import (
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
)

// ResolveRole is shared by dispatch, capture and native preparation so the role
// in retained inputs is also the role delivered to the agent and its tools.
func ResolveRole(request Request) (Request, error) {
	if request.Invocation.Role != "" {
		if request.Role != "" && request.Role != request.Invocation.Role {
			return request, fmt.Errorf("agent role %q conflicts with invocation role %q", request.Role, request.Invocation.Role)
		}
		request.Role = request.Invocation.Role
	}
	if request.Role == "" {
		request.Role = config.DefaultRole(request.Invocation.Skill)
	}
	if request.Role == "" {
		return request, fmt.Errorf("assignment %q requires an explicit role for an unknown skill or instruction-only task", request.ID)
	}
	return request, config.ValidateRole(request.Role)
}

func reviewerInvocation(call config.Invocation) (config.Invocation, error) {
	if call.Role != "" && call.Role != "reviewer" {
		return call, fmt.Errorf("reviewer invocations must have the reviewer role")
	}
	call.Role = "reviewer"
	return call, nil
}
