package cli

import (
	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/mcp"
)

func mcpCmd() *cobra.Command {
	var conversation string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Run the MCP server over stdio (started by your AI agent)",
		Long: `Run Devpeek's MCP server over stdio. Agents start this
themselves; register it once:

  Claude Code:  claude mcp add --scope user devpeek -- devpeek mcp
  Codex:        add to ~/.codex/config.toml
                  [mcp_servers.devpeek]
                  command = "devpeek"
                  args = ["mcp"]

All results are redacted. The daemon must be running (devpeek start).`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := ctxWithSignals()
			defer cancel()
			return mcp.Run(ctx, mcp.Options{Conversation: conversation})
		},
	}
	// Set by Devpeek when the panel chat starts an agent.
	cmd.Flags().StringVar(&conversation, "conversation", "", "the Devpeek panel chat this server belongs to")
	_ = cmd.Flags().MarkHidden("conversation")
	return cmd
}
