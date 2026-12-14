package cli

import (
	"context"
	"fmt"

	"github.com/spf13/cobra"
)

func resetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "reset",
		Short: "Clear captured requests, console entries, WebSocket frames, user actions, screenshots, moments and backend data (the browser stays open)",
		Long: "Clear everything Devpeek has captured so far, for a clean start before reproducing a bug.\n" +
			"Tabs and the browser stay as they are. Saved snapshots are not affected.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			var res struct {
				Requests int `json:"requests_removed"`
				Console  int `json:"console_removed"`
			}
			if err := c.Post(context.Background(), "/v1/reset", map[string]string{}, &res); err != nil {
				return err
			}
			fmt.Printf("%s cleared %d requests and %d console entries\n", green("✓"), res.Requests, res.Console)
			return nil
		},
	}
}
