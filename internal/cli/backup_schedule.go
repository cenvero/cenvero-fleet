// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/webui"
	"github.com/spf13/cobra"
)

// backupPeriods are the words for how often, and what the schedule keeps of them.
var backupPeriods = map[string]string{"day": "day", "daily": "day", "week": "week", "weekly": "week", "off": ""}

// scheduleShown is the schedule as `fleet backup schedule --json` prints it.
type scheduleShown struct {
	Every  string    `json:"every"` // "day", "week" or "" for never
	Keep   int       `json:"keep"`
	Folder string    `json:"folder"`
	Next   time.Time `json:"next,omitzero"`
	Last   string    `json:"last,omitempty"` // the newest one it made
	Error  string    `json:"error,omitempty"`
}

// newBackupScheduleCommand is `fleet backup schedule`.
func newBackupScheduleCommand(configDir *string) *cobra.Command {
	var keep int
	var folder string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "schedule [day|week|off]",
		Short: "Show or set when backups are made by themselves",
		Long: "Have a backup made every day or every week, and the oldest ones deleted. Without\n" +
			"an argument or an option it shows the schedule.\n\n" +
			"The background helper makes them, whether or not the daemon runs, when this\n" +
			"computer is on (`fleet helper status` shows its task \"backup\"). Only backups that\n" +
			"were made by the schedule are deleted for newer ones, never one you made.\n\n" +
			"A backup holds the controller's keys and secrets. They are kept in a private folder\n" +
			"beside the config directory (its name with -backups at the end) unless you choose\n" +
			"another; one on another disk also helps when this one breaks. While a folder you\n" +
			"chose is not there, such as on a disk that is not connected, none is made, and it\n" +
			"is tried again every hour.\n\n" +
			"Examples:\n" +
			"  fleet backup schedule                       # show it\n" +
			"  fleet backup schedule day                   # every day, the newest 7 are kept\n" +
			"  fleet backup schedule week --keep 8         # every week, the newest 8\n" +
			"  fleet backup schedule day --folder /mnt/disk/fleet\n" +
			"  fleet backup schedule --folder default      # Fleet's own folder again\n" +
			"  fleet backup schedule off                   # none any more; what there is stays",
		Args:         cobra.MaximumNArgs(1),
		ValidArgs:    []string{"day", "week", "off"},
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !core.IsInitialized(*configDir) {
				return fmt.Errorf("fleet is not initialized at %s, so there is nothing to back up", *configDir)
			}
			index, err := core.ReadBackups(*configDir)
			if err != nil {
				return err
			}
			change := len(args) > 0 || cmd.Flags().Changed("keep") || cmd.Flags().Changed("folder")
			if !change {
				return showBackupSchedule(cmd.OutOrStdout(), cmd, *configDir, index, asJSON)
			}
			s := index.Schedule
			if len(args) > 0 {
				every, known := backupPeriods[args[0]]
				if !known {
					return fmt.Errorf("%q is neither day, week nor off", args[0])
				}
				s.Every = every
			}
			if s.Keep = cmp.Or(s.Keep, core.DefaultBackupsKept); cmd.Flags().Changed("keep") {
				s.Keep = keep
			}
			app, err := openApp(*configDir)
			if err != nil {
				return err
			}
			defer app.Close()
			if cmd.Flags().Changed("folder") {
				if s.Folder, err = backupFolder(app, folder); err != nil {
					return err
				}
			}
			if err := app.SetBackupSchedule(s.Every, s.Keep, s.Folder); err != nil {
				return err
			}
			if s.Every != "" && helperSupported() && !tokenPresented(cmd, "") {
				_, _ = core.EnsureHelper(*configDir, launchHelperProcess)
			}
			if index, err = core.ReadBackups(*configDir); err != nil {
				return err
			}
			return showBackupSchedule(cmd.OutOrStdout(), cmd, *configDir, index, asJSON)
		},
	}
	cmd.Flags().IntVar(&keep, "keep", core.DefaultBackupsKept, "how many backups of the schedule are kept, 1 to 1000")
	cmd.Flags().StringVar(&folder, "folder", "", "where they go; \"default\" is Fleet's own folder beside the config directory")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the schedule as JSON")
	return cmd
}

// backupFolder checks a folder for backups: like the apps, it must not be one of
// the controller's own, where a backup would hold those before it.
func backupFolder(app *core.App, given string) (string, error) {
	if given == "" {
		return "", errors.New("--folder: give a folder, or \"default\" for Fleet's own")
	}
	if given == "default" {
		return "", nil
	}
	folder, err := filepath.Abs(given)
	if err != nil {
		return "", err
	}
	if err := webui.CheckBackupPath(app, folder); err != nil {
		if webui.IsProtected(err) {
			return "", fmt.Errorf("backups cannot go into %s: it is one of the controller's own folders", folder)
		}
		return "", err
	}
	if folder == core.BackupFolder(app.ConfigDir) {
		return "", nil
	}
	return folder, nil
}

func showBackupSchedule(w io.Writer, cmd *cobra.Command, configDir string, index core.BackupIndex, asJSON bool) error {
	s := index.Schedule
	shown := scheduleShown{Every: s.Every, Keep: cmp.Or(s.Keep, core.DefaultBackupsKept), Folder: cmp.Or(s.Folder, core.BackupFolder(configDir)), Error: s.Error}
	now := time.Now()
	if at, due := s.Next(index.Backups); due {
		if shown.Next = at.UTC(); at.Before(now) {
			shown.Next = now.UTC()
		}
	}
	for _, b := range index.Backups { // the newest one first
		if b.Scheduled {
			shown.Last = b.File
			break
		}
	}
	if asJSON {
		return writeJSON(cmd, shown)
	}
	if s.Every == "" {
		fmt.Fprintln(w, "No backups are made by themselves. `fleet backup schedule day` has one made every day.")
		return nil
	}
	kept := fmt.Sprintf("the newest %d are kept", shown.Keep)
	if shown.Keep == 1 {
		kept = "only the newest one is kept"
	}
	fmt.Fprintf(w, "A backup is made every %s, and %s.\n", s.Every, kept)
	fmt.Fprintf(w, "Folder: %s\n", helperText(shown.Folder))
	next := "within a few minutes"
	if shown.Next.After(now.Add(5 * time.Minute)) {
		next = helperTime(shown.Next)
	}
	fmt.Fprintf(w, "Next:   %s\n", next)
	if shown.Last != "" {
		fmt.Fprintf(w, "Last:   %s\n", helperText(shown.Last))
	}
	if shown.Error != "" {
		fmt.Fprintf(w, "The last one could not be made: %s\n", helperText(shown.Error))
	}
	if !helperSupported() {
		fmt.Fprintln(w, "This is a development build, which does not run the background helper that makes them.")
	}
	return nil
}
