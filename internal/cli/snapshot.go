package cli

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/snapdiff"
	"github.com/dineshanjana/devpeek/internal/snapshot"
)

func snapshotCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "snapshot",
		Aliases: []string{"snap"},
		Short:   "Save the captured traffic under a name, to compare it later with devpeek diff",
		Long: "Save the captured traffic under a name (redacted, in ~/.devpeek/snapshots), so you can\n" +
			"compare it with what happens after a code change:\n\n" +
			"  1. reproduce the bug             devpeek snapshot save before\n" +
			"  2. change the code, repeat the same steps in the browser\n" +
			"  3. see what changed              devpeek diff before",
	}
	var note, since, host, tab string
	var force bool
	save := &cobra.Command{
		Use:   "save <name>",
		Short: "Save the currently captured requests",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			var info snapshot.Info
			req := api.SaveSnapshotRequest{Name: args[0], Note: note, Since: since, Host: host, Tab: tab, Overwrite: force}
			if err := c.Post(context.Background(), "/v1/snapshots", req, &info); err != nil {
				return err
			}
			fmt.Printf("%s saved snapshot %s (%d requests)\n", green("✓"), bold(info.Name), info.Requests)
			fmt.Println(dim("  repeat the flow after your change, then: devpeek diff " + info.Name))
			return nil
		},
	}
	save.Flags().StringVar(&note, "note", "", "a note to remember what this snapshot is")
	save.Flags().StringVar(&since, "since", "", "only requests newer than this (5m, 1h)")
	save.Flags().StringVar(&host, "host", "", "only requests to hosts containing this")
	save.Flags().StringVar(&tab, "tab", "", "only this tab")
	save.Flags().BoolVarP(&force, "force", "f", false, "replace an existing snapshot with the same name")

	var asJSON bool
	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List saved snapshots",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			var res struct {
				Items []snapshot.Info `json:"items"`
				Dir   string          `json:"dir"`
			}
			if err := c.Get(context.Background(), "/v1/snapshots", nil, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(res)
			}
			if len(res.Items) == 0 {
				fmt.Println("No snapshots yet. Save one with: devpeek snapshot save <name>")
				return nil
			}
			rows := [][]cell{}
			for _, s := range res.Items {
				rows = append(rows, []cell{tc(s.Name), cc(s.CreatedAt.Local().Format("Jan 02 15:04"), dim),
					cr(strconv.Itoa(s.Requests)), cr(fmtSize(s.SizeBytes)), tc(s.Note)})
			}
			printTable(os.Stdout, []string{"NAME", "SAVED", "REQS", "SIZE", "NOTE"}, rows)
			fmt.Println(dim("stored in " + res.Dir))
			return nil
		},
	}
	list.Flags().BoolVar(&asJSON, "json", false, "output JSON")

	rm := &cobra.Command{
		Use:     "rm <name>...",
		Aliases: []string{"delete"},
		Short:   "Delete snapshots",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			for _, name := range args {
				if err := c.Delete(context.Background(), "/v1/snapshots/"+url.PathEscape(name)); err != nil {
					return err
				}
				fmt.Printf("%s deleted %s\n", green("✓"), name)
			}
			return nil
		},
	}
	cmd.AddCommand(save, list, rm)
	return cmd
}

func diffCmd() *cobra.Command {
	var asJSON, bodies bool
	cmd := &cobra.Command{
		Use:   "diff <before> [after]",
		Short: "Compare a saved snapshot with the traffic since then (or with another snapshot)",
		Example: "  devpeek snapshot save before   # reproduce the bug first\n" +
			"  devpeek diff before            # after the fix, repeat the steps, then compare\n" +
			"  devpeek diff before after      # compare two saved snapshots",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			q := url.Values{"before": {args[0]}}
			if len(args) == 2 {
				q.Set("after", args[1])
			}
			var res snapdiff.Result
			if err := c.Get(context.Background(), "/v1/diff", q, &res); err != nil {
				return err
			}
			if asJSON {
				return printJSON(res)
			}
			printDiff(res, bodies)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	cmd.Flags().BoolVar(&bodies, "bodies", true, "show request/response body changes for fixed and failing endpoints")
	return cmd
}

func printDiff(res snapdiff.Result, bodies bool) {
	fmt.Printf("%s %s → %s  %s\n", bold("diff"), res.Before, res.After,
		dim(fmt.Sprintf("(%d → %d API and page requests; scripts, styles and images are skipped)", res.BeforeCount, res.AfterCount)))
	fmt.Println("  " + res.Verdict)
	if len(res.Changes) == 0 {
		if res.AfterCount > 0 {
			fmt.Println(dim(fmt.Sprintf("  %d endpoints behaved the same.", res.Unchanged)))
		}
		return
	}
	style := map[string]struct {
		icon  string
		color func(string) string
	}{
		snapdiff.Regressed: {"✗", red}, snapdiff.StillFailing: {"✗", yellow}, snapdiff.Fixed: {"✓", green},
		snapdiff.New: {"+", cyan}, snapdiff.Gone: {"−", dim}, snapdiff.StatusChanged: {"~", yellow},
		snapdiff.ShapeChanged: {"~", blue}, snapdiff.Slower: {"▼", yellow}, snapdiff.Faster: {"▲", green},
	}
	fmt.Println()
	for _, ch := range res.Changes {
		st := style[ch.Kind]
		fmt.Printf("  %s %s  %s\n", st.color(st.icon), bold(ch.Endpoint), st.color(ch.Summary))
		ids := []string{}
		if ch.Before != nil {
			ids = append(ids, fmt.Sprintf("before #%d", ch.Before.LastID))
		}
		if ch.After != nil {
			ids = append(ids, fmt.Sprintf("after #%d", ch.After.LastID))
		}
		if len(ids) > 0 && ch.Kind != snapdiff.Gone {
			fmt.Println(dim("      " + strings.Join(ids, " · ")))
		}
		for _, f := range ch.FieldsAdded {
			fmt.Println(green("      + " + f))
		}
		for _, f := range ch.FieldsGone {
			fmt.Println(red("      − " + f))
		}
		for _, f := range ch.TypesChanged {
			fmt.Println(yellow("      ~ " + f))
		}
		if bodies {
			printBodyDiff("request body", ch.RequestDiff)
			printBodyDiff("response body", ch.ResponseDiff)
		}
	}
	if res.Unchanged > 0 {
		fmt.Println()
		fmt.Println(dim(fmt.Sprintf("%d endpoints behaved the same.", res.Unchanged)))
	}
}

func printBodyDiff(title, diff string) {
	if diff == "" {
		return
	}
	fmt.Println(dim("      " + title + ":"))
	for _, line := range strings.Split(strings.TrimRight(diff, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "- "):
			fmt.Println("        " + red(line))
		case strings.HasPrefix(line, "+ "):
			fmt.Println("        " + green(line))
		default:
			fmt.Println("        " + dim(line))
		}
	}
}
