// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/cenvero/fleet/internal/update"
)

// Kinds of settings.
const (
	SettingSwitch = "switch"
	SettingNumber = "number"
	SettingText   = "text"
	SettingChoice = "choice"
)

// Setting is a setting of config.toml that `fleet config set` and the apps can
// change, with what somebody has to know who has never seen that file.
type Setting struct {
	Key     string
	Section string
	Title   string
	Help    string
	Kind    string
	Choices []SettingOption
	// Min and Max bound a number.
	Min, Max int
	// Restart: it counts only once the daemon has been started again.
	Restart bool
	// Warning is what to say before it is changed to Danger, or to anything when
	// Danger is "".
	Warning, Danger string

	aliases []string
	get     func(Config) string
	set     func(cfg *Config, value string) error
}

// SettingOption is a value that a setting can have.
type SettingOption struct {
	Value string `json:"value"`
	Title string `json:"title"`
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// ParseOnOff reads a switch.
func ParseOnOff(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "on", "true", "yes", "1", "enable", "enabled":
		return true, nil
	case "off", "false", "no", "0", "disable", "disabled":
		return false, nil
	}
	return false, fmt.Errorf("invalid value %q: expected on or off", value)
}

// ParseSize reads a size such as 512K or 2M.
func ParseSize(s string) (int64, error) {
	upper := strings.TrimSuffix(strings.ToUpper(strings.TrimSpace(s)), "B")
	unit := int64(1)
	for i, letter := range []string{"K", "M", "G"} {
		if rest, ok := strings.CutSuffix(upper, letter); ok {
			upper, unit = rest, 1<<(10*(i+1))
			break
		}
	}
	n, err := strconv.ParseInt(strings.TrimSpace(upper), 10, 64)
	if err != nil || n < 0 || n > (1<<62)/unit {
		return 0, fmt.Errorf("%q is not a size", s)
	}
	return n * unit, nil
}

func setSwitch(key string, set func(*Config, bool)) func(*Config, string) error {
	return func(cfg *Config, value string) error {
		on, err := ParseOnOff(value)
		if err != nil {
			return fmt.Errorf("invalid %s %q: use on or off", key, value)
		}
		set(cfg, on)
		return nil
	}
}

const (
	sectionServers  = "Servers"
	sectionUpdates  = "Updates"
	sectionFiles    = "Files"
	sectionHistory  = "History"
	sectionComputer = "This computer"
)

var settings = []Setting{
	{
		Key: "metrics-interval", Section: sectionServers, Title: "Measure servers", Kind: SettingChoice, Restart: true, aliases: []string{"metrics_poll_interval"},
		Help:    "How often Fleet asks every server for its load, its memory and its disk. More often shows changes sooner and is more work for all",
		Choices: []SettingOption{{"30s", "Every 30 seconds"}, {"1m", "Every minute"}, {"5m", "Every 5 minutes"}, {"15m", "Every 15 minutes"}, {"1h", "Every hour"}},
		get:     func(c Config) string { return c.Runtime.MetricsPollInterval },
		set: func(c *Config, v string) error {
			if d, err := ParseFlexDuration(v); err != nil || d.Seconds() < 10 || d.Hours() > 24 {
				return fmt.Errorf("invalid metrics-interval %q: give a time from 10s to 24h", v)
			} else {
				c.Runtime.MetricsPollInterval = d.String()
			}
			return nil
		},
	},
	{
		Key: "session-grace", Section: sectionServers, Title: "Keep a terminal after the connection breaks", Kind: SettingChoice, aliases: []string{"session-reconnect-grace", "session_reconnect_grace"},
		Help:    "How long a server keeps your terminal when the connection is lost, so that you can go on where you were",
		Choices: []SettingOption{{"0", "Not at all"}, {"5m", "5 minutes"}, {"10m", "10 minutes"}, {"30m", "30 minutes"}, {"1h", "An hour"}, {"24h", "A day"}},
		get:     func(c Config) string { return cmp.Or(c.Runtime.SessionReconnectGrace, DefaultSessionReconnectGrace) },
		set: func(c *Config, v string) error {
			if err := ValidateSessionGrace(v); err != nil {
				return fmt.Errorf("invalid session-grace %q: %w", v, err)
			}
			c.Runtime.SessionReconnectGrace = v
			return nil
		},
	},
	{
		Key: "agent-port", Section: sectionServers, Title: "Port of new agents", Kind: SettingNumber, Min: 1, Max: 65535, aliases: []string{"default_agent_port"},
		Help: "The port through which Fleet reaches a server that is added from now on. Servers you have already keep theirs",
		get:  func(c Config) string { return strconv.Itoa(cmp.Or(c.Runtime.DefaultAgentPort, 2222)) },
		set: func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 65535 {
				return fmt.Errorf("invalid agent-port %q: give a number from 1 to 65535", v)
			}
			c.Runtime.DefaultAgentPort = n
			return nil
		},
	},
	{
		Key: "update-policy", Section: sectionUpdates, Title: "New versions of Fleet", Kind: SettingChoice, aliases: []string{"updates.policy"},
		Help:    "What Fleet does when there is a newer version of itself. This is not about the updates of your servers",
		Choices: []SettingOption{{string(update.PolicyAutoUpdate), "Keep the agents up to date"}, {string(update.PolicyNotifyOnly), "Only tell me"}, {string(update.PolicyDisabled), "Do not look"}},
		get:     func(c Config) string { return string(c.Updates.Policy) },
		set: func(c *Config, v string) error {
			if err := update.Policy(v).Validate(); err != nil {
				return fmt.Errorf("invalid update-policy %q: use auto-update, notify-only or disabled", v)
			}
			c.Updates.Policy = update.Policy(v)
			return nil
		},
	},
	{
		Key: "update-channel", Section: sectionUpdates, Title: "Which versions", Kind: SettingChoice, aliases: []string{"updates.channel"},
		Help:    "Test versions have new things sooner, and more mistakes",
		Choices: []SettingOption{{"stable", "Finished ones"}, {"beta", "Test versions too"}},
		get:     func(c Config) string { return c.Updates.Channel },
		set: func(c *Config, v string) error {
			if v != "stable" && v != "beta" {
				return fmt.Errorf("invalid update-channel %q: use stable or beta", v)
			}
			c.Updates.Channel = v
			return nil
		},
	},
	{
		Key: "agent-auto-sync", Section: sectionUpdates, Title: "Update agents by themselves", Kind: SettingSwitch, aliases: []string{"agent_auto_sync"},
		Help: "Fleet looks every hour whether the agents on your servers have its version. It updates them only when new versions are to be kept up to date",
		get:  func(c Config) string { return onOff(c.Updates.AgentAutoSyncEnabled()) },
		set:  setSwitch("agent-auto-sync", func(c *Config, on bool) { c.Updates.AgentAutoSync = &on }),
	},
	{
		Key: "edit-backups", Section: sectionFiles, Title: "Earlier versions of files you edit", Kind: SettingNumber, Min: 0, Max: 100, aliases: []string{"edit_backups"},
		Help: "How many earlier versions of each file Fleet keeps on this computer, so that you can go back. 0 keeps none",
		get:  func(c Config) string { return strconv.Itoa(c.Runtime.FileEdit.EffectiveBackups()) },
		set: func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("invalid edit-backups %q: give a number from 0 to 100", v)
			}
			c.Runtime.FileEdit.Backups = &n
			return nil
		},
	},
	{
		Key: "edit-max-size", Section: sectionFiles, Title: "Largest file to edit", Kind: SettingChoice, aliases: []string{"edit_max_size"},
		Help:    "Larger files of a server can be downloaded, but not opened in the editor",
		Choices: []SettingOption{{"512K", "512 KB"}, {"1M", "1 MB"}, {"2M", "2 MB"}, {"4M", "4 MB"}, {"8M", "8 MB"}},
		get:     func(c Config) string { return sizeText(c.Runtime.FileEdit.EffectiveMaxBytes()) },
		set: func(c *Config, v string) error {
			n, err := ParseSize(v)
			if err != nil || n <= 0 {
				return fmt.Errorf("invalid edit-max-size %q: give a size such as 512K or 2M (at most 8M)", v)
			}
			c.Runtime.FileEdit.MaxBytes = n
			return nil
		},
	},
	{
		Key: "edit-require-hash", Section: sectionFiles, Title: "Programs must say which version they change", Kind: SettingSwitch, aliases: []string{"edit_require_hash"},
		Help: "A program that changes a file on a server has to name the version it has read. So it cannot overwrite what somebody else did meanwhile",
		get:  func(c Config) string { return onOff(c.Runtime.FileEdit.RequireHash) },
		set:  setSwitch("edit-require-hash", func(c *Config, on bool) { c.Runtime.FileEdit.RequireHash = on }),
	},
	{
		Key: "transfer-streams", Section: sectionFiles, Title: "Connections for one file", Kind: SettingNumber, Min: 1, Max: 32, aliases: []string{"parallel_streams"},
		Help: "A large file is copied in several pieces at once. More are faster over long distances, fewer leave room for others",
		get: func(c Config) string {
			return strconv.Itoa(cmp.Or(c.Runtime.FileTransfer.ParallelStreams, DefaultParallelStreams))
		},
		set: func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 32 {
				return fmt.Errorf("invalid transfer-streams %q: give a number from 1 to 32", v)
			}
			c.Runtime.FileTransfer.ParallelStreams = n
			return nil
		},
	},
	{
		Key: "job-log-retention", Section: sectionHistory, Title: "Keep the output of background jobs", Kind: SettingChoice, aliases: []string{"job_log_retention", "job-logs", "jobs-retention"},
		Help:    "After that time it is deleted here and on the servers",
		Choices: []SettingOption{{"24h", "A day"}, {"7d", "A week"}, {"30d", "A month"}, {"90d", "3 months"}, {"off", "For good"}},
		get:     func(c Config) string { return cmp.Or(c.Runtime.JobLogRetention, DefaultJobLogRetention) },
		set: func(c *Config, v string) error {
			if err := ValidateRetention(v); err != nil {
				return fmt.Errorf("invalid job-log-retention %q: %w", v, err)
			}
			c.Runtime.JobLogRetention = v
			return nil
		},
	},
	{
		Key: "listen-address", Section: sectionComputer, Title: "Where servers that call home reach Fleet", Kind: SettingText, Restart: true, aliases: []string{"listen_address"},
		Help:    "An address of this computer and a port. 127.0.0.1:9443 is for this computer alone, 0.0.0.0:9443 lets servers in the network connect",
		Warning: "Other computers can reach this port then. Only servers you have let in get any further",
		get:     func(c Config) string { return c.Runtime.ListenAddress },
		set: func(c *Config, v string) error {
			host, port, err := net.SplitHostPort(v)
			n, numeric := strconv.Atoi(port)
			switch {
			case err != nil || numeric != nil || n < 1 || n > 65535:
				return fmt.Errorf("invalid listen-address %q: give an address and a port, such as 0.0.0.0:9443", v)
			case host != "" && net.ParseIP(strings.Trim(host, "[]")) == nil && host != "localhost":
				return fmt.Errorf("invalid listen-address %q: give the number of an address of this computer, not a name", v)
			}
			if _, control, err := net.SplitHostPort(c.Runtime.ControlAddress); err == nil && control == port {
				return fmt.Errorf("invalid listen-address %q: Fleet uses port %s for itself", v, port)
			}
			c.Runtime.ListenAddress = v
			return nil
		},
	},
	{
		Key: "app.enabled", Section: sectionComputer, Title: "Apps may connect", Kind: SettingSwitch, aliases: []string{"app-enabled"},
		Help:    "The apps on this computer talk to Fleet in the background. Nobody else can use that",
		Warning: "This app cannot connect any more then. Only `fleet config set app.enabled on` in a terminal turns it on again", Danger: "off",
		get: func(c Config) string { return onOff(c.App.EndpointEnabled()) },
		set: setSwitch("app.enabled", func(c *Config, on bool) { c.App.Enabled = &on }),
	},
}

func sizeText(n int64) string {
	for _, unit := range []struct {
		size int64
		name string
	}{{1 << 20, "M"}, {1 << 10, "K"}} {
		if n%unit.size == 0 {
			return strconv.FormatInt(n/unit.size, 10) + unit.name
		}
	}
	return strconv.FormatInt(n, 10)
}

// SameSetting reports whether two values mean the same: "24h" and "1d", or "0" and
// "off".
func SameSetting(a, b string) bool {
	if a == b {
		return true
	}
	never := []string{"0", "0s", "off", "never", "disabled"}
	if slices.Contains(never, a) || slices.Contains(never, b) {
		return slices.Contains(never, a) && slices.Contains(never, b)
	}
	x, errX := ParseFlexDuration(a)
	y, errY := ParseFlexDuration(b)
	return errX == nil && errY == nil && x == y
}

// Settings lists the settings, those of a section together.
func Settings() []Setting { return slices.Clone(settings) }

// FindSetting returns the setting with that key, or one of its older names.
func FindSetting(key string) (Setting, bool) {
	i := slices.IndexFunc(settings, func(s Setting) bool { return s.Key == key || slices.Contains(s.aliases, key) })
	if i < 0 {
		return Setting{}, false
	}
	return settings[i], true
}

// Get returns its value in a configuration.
func (s Setting) Get(cfg Config) string { return s.get(cfg) }

// Set changes it in a configuration.
func (s Setting) Set(cfg *Config, value string) error { return s.set(cfg, strings.TrimSpace(value)) }

// ErrSettingChanged: it is not what the caller took it for.
var ErrSettingChanged = errors.New("the setting was changed meanwhile")

// SaveSetting changes a setting in config.toml. With previous, nothing is written
// when it has another value by now.
func SaveSetting(configDir string, s Setting, value string, previous *string) error {
	_, err := ModifyConfig(configDir, func(cfg *Config) error {
		if previous != nil && s.Get(*cfg) != *previous {
			return ErrSettingChanged
		}
		if err := s.Set(cfg, value); err != nil {
			return err
		}
		return cfg.Validate()
	})
	return err
}
