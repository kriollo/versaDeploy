package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/user/versaDeploy/internal/monitor"
	"github.com/user/versaDeploy/internal/provision"
	"github.com/user/versaDeploy/internal/version"
)

// agentCmd is versa on the server: what the monitor's systemd units run.
var agentCmd = &cobra.Command{Use: "agent", Short: "The server side of `versa monitor` (run by systemd)", Hidden: true}

var agentCollectCmd = &cobra.Command{
	Use: "collect", Short: "Read the server every minute and send the alerts", Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return monitor.NewCollector(version.Version).Loop(ctx)
	},
}

var agentServeCmd = &cobra.Command{
	Use: "serve", Short: "Serve the dashboard over HTTPS", Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		s, err := monitor.NewServer(provision.MonitorDir, provision.MonitorDataDir)
		if err != nil {
			return err
		}
		return s.Listen(ctx)
	},
}

// agentFileCmd runs as a project's owner, started by the collector.
var agentFileCmd = &cobra.Command{
	Use: "file OP ROOT PATH ARG", Short: "One operation of the dashboard's file browser", Args: cobra.ExactArgs(4),
	Run: func(_ *cobra.Command, a []string) {
		if err := monitor.FileOp(a[0], a[1], a[2], a[3], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err) // the collector reads the code
			os.Exit(1)
		}
	},
}

var monitorCmd = &cobra.Command{
	Use:   "monitor [environment]",
	Short: "Show (or remove) the dashboard installed on the server",
	Long: `The monitor is optional: add provision.monitor (dashboard) or provision.alerts to
deploy.yml and install it with

  versa provision ENV --only monitor

This command shows its address, services and certificate. --remove uninstalls it, with its
history, for every project on the server.`,
	Example: `  versa monitor production
  versa monitor production --remove`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		client, user, v, done, err := adminSession(cmd, args[0])
		if err != nil {
			return err
		}
		defer done()
		if remove, _ := cmd.Flags().GetBool("remove"); remove {
			if yes, _ := cmd.Flags().GetBool("yes"); !yes {
				fmt.Printf("Remove the monitor and its history from %s? [y/N]: ", args[0])
				var answer string
				_, _ = fmt.Scanln(&answer)
				if strings.ToLower(strings.TrimSpace(answer)) != "y" {
					return fmt.Errorf("cancelled")
				}
			}
			return provision.Run(client, user, provision.MonitorRemoveBundle(), os.Stdout)
		}
		if err := provision.Exec(client, user, provision.MonitorStatusCommand, os.Stdout); err != nil {
			return fmt.Errorf("versa provision %s --only monitor installs it", args[0])
		}
		if v.Monitor != nil {
			fmt.Println("Address:   " + provision.MonitorURL(cmp.Or(v.Domain, "<server>"), v.Monitor.Port))
		}
		return nil
	},
}

var doctorCmd = &cobra.Command{
	Use:   "doctor [environment]",
	Short: "Check a server: disk, memory, services, backups, certificates, security, sizes",
	Long: `Reads the server over provision.ssh (root) and says what needs attention and how to fix
it. It changes nothing on the server, and the server doesn't need the monitor installed.
The exit code is 1 when something is critical, so a CI job can run it.

  --vulns   also ask osv.dev about the installed system packages (their names and
            versions are sent from this machine)`,
	Example: `  versa doctor production
  versa doctor production --vulns
  versa doctor production --json`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		client, user, v, done, err := adminSession(cmd, args[0])
		if err != nil {
			return err
		}
		defer done()
		var out strings.Builder
		if err := provision.Exec(client, user, monitor.ProbeScript(true, []monitor.Project{{Name: v.Project, RemotePath: v.RemotePath}}), &out); err != nil && out.Len() == 0 {
			return fmt.Errorf("reading the server: %w", err)
		}
		lang := "en"
		if l := os.Getenv("LC_ALL") + os.Getenv("LC_MESSAGES") + os.Getenv("LANG"); strings.HasPrefix(l, "es") {
			lang = "es"
		}
		s := monitor.Parse(out.String(), time.Now())
		if s.Mem.TotalMB == 0 {
			return fmt.Errorf("the server's state couldn't be read")
		}
		findings := monitor.Check(s, lang)
		var vulns []monitor.Vuln
		if with, _ := cmd.Flags().GetBool("vulns"); with {
			if vulns, err = monitor.NewScanner().Scan(cmd.Context(), s, nil); err != nil {
				return fmt.Errorf("vulnerabilities: %w", err)
			}
		}
		critical := 0
		for _, f := range findings {
			critical += btoi(f.Level == monitor.Critical)
		}
		if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(map[string]any{"snapshot": s, "findings": findings, "vulns": vulns}); err != nil {
				return err
			}
		} else {
			printDoctor(s, findings, vulns)
		}
		if critical > 0 {
			cmd.SilenceUsage = true
			return fmt.Errorf("%d critical problem(s)", critical)
		}
		return nil
	},
}

func printDoctor(s *monitor.Snapshot, findings []monitor.Finding, vulns []monitor.Vuln) {
	fmt.Printf("%s — %s, %d CPU, %d MB RAM (%d free), load %v\n\n", s.Host, s.OSName, s.CPUs, s.Mem.TotalMB, s.Mem.AvailableMB, s.Load)
	mark := map[string]string{monitor.Critical: "✗", monitor.Warning: "!", monitor.Info: "·"}
	for _, f := range findings {
		fmt.Printf("%s %s\n    → %s\n", mark[f.Level], f.Title, f.Fix)
	}
	if len(findings) == 0 {
		fmt.Println("✓ OK")
	}
	if vulns == nil {
		return
	}
	noFix := 0
	fmt.Println("\nVulnerabilities with a fix available:")
	for _, x := range vulns {
		if x.Fixed == "" {
			noFix++
			continue
		}
		fmt.Printf("  %-8s %-20s %s %s → %s\n", x.Severity, x.ID, x.Package, x.Installed, x.Fixed)
	}
	fmt.Printf("  (%d more have no published fix)\n", noFix)
}

func init() {
	monitorCmd.Flags().Bool("remove", false, "Uninstall the monitor and delete its history")
	monitorCmd.Flags().BoolP("yes", "y", false, "Don't ask for confirmation")
	doctorCmd.Flags().Bool("json", false, "Print everything as JSON")
	doctorCmd.Flags().Bool("vulns", false, "List the known vulnerabilities of the system's packages (osv.dev)")
	agentCmd.AddCommand(agentCollectCmd, agentServeCmd, agentFileCmd)
	rootCmd.AddCommand(agentCmd, monitorCmd, doctorCmd)
}
