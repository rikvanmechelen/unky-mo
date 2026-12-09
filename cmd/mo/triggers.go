package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/rvanmech/unky-mo/internal/config"
	moexec "github.com/rvanmech/unky-mo/internal/exec"
	"github.com/rvanmech/unky-mo/internal/pubsub"
	"github.com/rvanmech/unky-mo/internal/trigger"
	"github.com/rvanmech/unky-mo/internal/web"
	"github.com/spf13/cobra"
)

func triggersCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "triggers",
		Short: "Outside events (Pub/Sub) that start sessions in mo web: keys and log",
	}
	cmd.AddCommand(triggersKeyCmd(), triggersLogCmd(), triggersSignCmd())
	return cmd
}

func triggerStorePath() string {
	return filepath.Join(config.DefaultStateDir(), "triggers", "store.json")
}

// loadTriggers validates the [[trigger]]s and builds them for mo web. A
// trigger without its key is an error: it could never accept a message.
func loadTriggers(cfg *config.Config) ([]web.Trigger, *trigger.Store, error) {
	if len(cfg.Triggers) == 0 {
		return nil, nil, nil
	}
	if err := config.ValidateTriggers(cfg.Triggers); err != nil {
		return nil, nil, err
	}
	stateDir := config.DefaultStateDir()
	if err := config.PrivateStateDir(stateDir); err != nil {
		return nil, nil, err
	}
	token := pubsub.DefaultToken(moexec.DefaultCommander)
	var out []web.Trigger
	for _, tc := range cfg.Triggers {
		key, err := trigger.LoadKey(trigger.KeyPath(stateDir, tc.Name))
		if err != nil {
			return nil, nil, fmt.Errorf("trigger %s: %w (run 'mo triggers key %s')", tc.Name, err, tc.Name)
		}
		out = append(out, web.Trigger{Config: tc, Key: key, Source: pubsub.New(tc.Subscription, token)})
	}
	store, err := trigger.OpenStore(triggerStorePath(), nil)
	if err != nil {
		return nil, nil, err
	}
	return out, store, nil
}

func triggersKeyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "key <name>",
		Short: "Print a trigger's signing key, making it first if needed (give it to the sender)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := config.ValidTriggerName(args[0]); err != nil {
				return err
			}
			stateDir := config.DefaultStateDir()
			if err := config.PrivateStateDir(stateDir); err != nil {
				return err
			}
			key, created, err := trigger.LoadOrCreateKey(trigger.KeyPath(stateDir, args[0]))
			if err != nil {
				return err
			}
			if created {
				fmt.Fprintf(os.Stderr, "Made a new key for %s. The sender signs each message with it:\n", args[0])
				fmt.Fprintln(os.Stderr, "  attribute mo_ts  = unix seconds")
				fmt.Fprintln(os.Stderr, "  attribute mo_sig = hex(HMAC-SHA256(hex-decoded key, mo_ts + \".\" + data))")
			}
			fmt.Println(key)
			return nil
		},
	}
}

func triggersLogCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "log",
		Short: "Show what recent trigger events did, newest first",
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := trigger.OpenStore(triggerStorePath(), nil)
			if err != nil {
				return err
			}
			printTriggerLog(os.Stdout, store.Log())
			return nil
		},
	}
}

func printTriggerLog(w io.Writer, log []trigger.Record) {
	if len(log) == 0 {
		fmt.Fprintln(w, "No trigger events yet.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "WHEN\tTRIGGER\tACTION\tWINDOW\tEVENT\tNOTE")
	for _, r := range log {
		note := r.Reason
		if r.Prompted {
			note = strings.TrimSpace("prompted " + note)
		}
		event := r.Title
		if event == "" {
			event = r.EventID
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", r.At.Local().Format("2006-01-02 15:04"), r.Trigger, r.Action, r.WindowID, event, note)
	}
	_ = tw.Flush()
}

func triggersSignCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "sign <name>",
		Short: "Sign a message read from stdin and print gcloud's --attribute value (for testing a trigger)",
		Long: "Reads the message data from stdin and prints the attributes to publish it with, e.g.\n\n" +
			"  echo '{\"v\":1,…}' > ev.json\n" +
			"  gcloud pubsub topics publish TOPIC --message \"$(cat ev.json)\" --attribute \"$(mo triggers sign NAME < ev.json)\"",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := config.ValidTriggerName(args[0]); err != nil {
				return err
			}
			key, err := trigger.LoadKey(trigger.KeyPath(config.DefaultStateDir(), args[0]))
			if err != nil {
				return err
			}
			data, err := io.ReadAll(io.LimitReader(os.Stdin, trigger.MaxData+1))
			if err != nil {
				return err
			}
			data = []byte(strings.TrimRight(string(data), "\n"))
			if _, err := trigger.Parse(data); err != nil {
				return fmt.Errorf("mo would refuse this message: %w", err)
			}
			ts, sig := trigger.Sign(key, data, time.Now())
			fmt.Printf("%s=%s,%s=%s\n", trigger.AttrTimestamp, ts, trigger.AttrSignature, sig)
			return nil
		},
	}
}
