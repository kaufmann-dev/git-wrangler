package cli

import (
	_ "embed"

	"github.com/spf13/cobra"
)

// agentGuide teaches AI agents the tool. It is part of the binary, so it always
// describes the installed version; the published skill only points to it.
//
//go:embed agents.md
var agentGuide string

// agentsHelpTopic is a Cobra help topic: a command that cannot run and only
// prints its long text.
func agentsHelpTopic() *cobra.Command {
	return &cobra.Command{
		Use:   "agents",
		Short: "Guide for AI agents that use Git Wrangler.",
		Long:  agentGuide,
	}
}
