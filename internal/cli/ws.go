package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/model"
)

func wsCmd() *cobra.Command {
	var limit int
	var direction, grep string
	var follow, asJSON, reveal, full bool
	cmd := &cobra.Command{
		Use:   "ws [id]",
		Short: "List WebSocket connections, or show the messages of one",
		Example: "  devpeek ws                       connections with message counts\n" +
			"  devpeek ws 57                    newest messages of connection #57\n" +
			"  devpeek ws 57 --follow           stream new messages live\n" +
			"  devpeek ws 57 --direction sent --grep subscribe",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			if len(args) == 0 {
				return listSockets(asJSON)
			}
			id := strings.TrimPrefix(args[0], "#")
			q := url.Values{"limit": {strconv.Itoa(limit)}}
			if direction != "" {
				q.Set("direction", direction)
			}
			if grep != "" {
				q.Set("q", grep)
			}
			if reveal {
				q.Set("reveal", "true")
			}
			var res api.FramesResponse
			if err := c.Get(context.Background(), "/v1/requests/"+id+"/frames", q, &res); err != nil {
				return err
			}
			if asJSON && !follow {
				return printJSON(res)
			}
			if !asJSON {
				state := green("open")
				if !res.Open {
					state = dim("closed")
				}
				fmt.Printf("%s %s  %s  %s\n", bold("#"+id), res.URL, state,
					dim(fmt.Sprintf("↑ %d sent (%s) · ↓ %d received (%s)", res.Stats.Sent, fmtSize(res.Stats.BytesSent),
						res.Stats.Received, fmtSize(res.Stats.BytesReceived))))
				if res.Stats.Dropped > 0 {
					fmt.Println(dim(fmt.Sprintf("%d older messages were dropped (memory limit)", res.Stats.Dropped)))
				}
				if len(res.Items) == 0 && !follow {
					fmt.Println("No messages" + map[bool]string{true: " match.", false: " yet."}[grep != "" || direction != ""])
				}
				for _, f := range res.Items {
					printFrame(f, full)
				}
				if res.Truncated {
					fmt.Println(dim(fmt.Sprintf("showing newest %d of %d · use --limit to see more", res.Returned, res.TotalMatched)))
				}
			} else {
				for _, f := range res.Items {
					b, _ := json.Marshal(f)
					fmt.Printf("{\"event\":\"frame\",\"data\":%s}\n", b)
				}
			}
			if !follow {
				return nil
			}
			ctx, cancel := ctxWithSignals()
			defer cancel()
			sq := url.Values{"frames": {"true"}, "frames_of": {id}, "type": {"__none__"}}
			if reveal {
				sq.Set("reveal", "true")
			}
			resp, err := c.Raw(ctx, "/v1/stream", sq)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if !asJSON {
				fmt.Println(dim("following… (Ctrl+C to stop)"))
			}
			lowGrep := strings.ToLower(grep)
			return readSSE(ctx, resp.Body, func(event string, data []byte) {
				if event != "frame" {
					return
				}
				var ev struct {
					Frame model.WSFrame `json:"frame"`
				}
				if json.Unmarshal(data, &ev) != nil {
					return
				}
				f := ev.Frame
				if (direction != "" && f.Direction != direction) || (lowGrep != "" && !strings.Contains(strings.ToLower(f.Text), lowGrep)) {
					return
				}
				if asJSON {
					b, _ := json.Marshal(f)
					fmt.Printf("{\"event\":\"frame\",\"data\":%s}\n", b)
					return
				}
				printFrame(f, full)
			})
		},
	}
	cmd.Flags().IntVarP(&limit, "limit", "n", 30, "number of newest messages to show")
	cmd.Flags().StringVar(&direction, "direction", "", "only sent or received messages")
	cmd.Flags().StringVarP(&grep, "grep", "g", "", "only messages containing this text")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep streaming new messages")
	cmd.Flags().BoolVar(&full, "full", false, "show whole messages instead of one line each")
	cmd.Flags().BoolVar(&reveal, "reveal", false, "show secrets unredacted (local terminal only)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output JSON")
	return cmd
}

func listSockets(asJSON bool) error {
	c, err := mustClient()
	if err != nil {
		return err
	}
	var res api.ListResponse[api.RequestSummary]
	if err := c.Get(context.Background(), "/v1/requests", url.Values{"type": {"websocket"}, "limit": {"200"}}, &res); err != nil {
		return err
	}
	if asJSON {
		return printJSON(res)
	}
	if len(res.Items) == 0 {
		fmt.Println("No WebSocket connections captured yet.")
		fmt.Println(dim("Dev-server live-reload sockets (Vite, Next.js, webpack) are ignored on purpose."))
		return nil
	}
	rows := [][]cell{}
	for _, r := range res.Items {
		state := cc("open", green)
		switch {
		case r.State == model.StateFailed:
			state = cc("failed", red)
		case r.State == model.StateFinished:
			state = cc("closed", dim)
		case r.Status == 0:
			state = cc("connecting", yellow)
		}
		st := r.WebSocket
		if st == nil {
			st = &model.WSStats{}
		}
		rows = append(rows, []cell{
			cr("#" + strconv.FormatUint(r.ID, 10)), cc(r.Time.Local().Format("15:04:05"), dim), state,
			cr(strconv.Itoa(st.Sent)), cr(strconv.Itoa(st.Received)), cr(fmtSize(st.BytesSent + st.BytesReceived)),
			tc(strings.TrimPrefix(strings.TrimPrefix(r.URL, "ws://"), "wss://")),
		})
	}
	printTable(os.Stdout, []string{"ID", "OPENED", "STATE", "SENT", "RECV", "BYTES", "URL"}, rows)
	fmt.Println(dim("devpeek ws <id> shows a connection's messages"))
	return nil
}

func printFrame(f model.WSFrame, full bool) {
	arrow := green("↑")
	if f.Direction == "received" {
		arrow = cyan("↓")
	}
	ts := dim(f.Time.Local().Format("15:04:05.000"))
	if f.Error != "" {
		fmt.Printf("%s %s %s\n", ts, red("✗"), red(f.Error))
		return
	}
	var text string
	switch {
	case f.Base64:
		text = dim(fmt.Sprintf("binary, %s", fmtSize(int64(f.Size))))
	case f.Opcode == 8:
		text = dim("close")
	case f.Opcode == 9 || f.Opcode == 10:
		text = dim(map[int]string{9: "ping", 10: "pong"}[f.Opcode])
	case full:
		text = "\n" + indent(prettyBody(f.Text), "    ")
	default:
		text = truncMiddle(strings.Join(strings.Fields(f.Text), " "), max(20, termWidth()-32))
	}
	if f.Truncated && !f.Base64 {
		text += dim(fmt.Sprintf(" (truncated, %s)", fmtSize(int64(f.Size))))
	}
	fmt.Printf("%s %s %s\n", ts, arrow, text)
}
