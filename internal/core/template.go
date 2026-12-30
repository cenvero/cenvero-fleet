// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/cenvero/fleet/internal/fsx"
	"github.com/cenvero/fleet/internal/logs"
)

type ServerTemplate struct {
	Name        string            `toml:"name" json:"name,omitempty"`
	Description string            `toml:"description" json:"description,omitempty"`
	Services    []TemplateService `toml:"services" json:"services,omitempty"`
	Firewall    TemplateFirewall  `toml:"firewall" json:"firewall"`
}

type TemplateService struct {
	Name     string `toml:"name" json:"name"`
	LogPath  string `toml:"log_path" json:"log_path,omitempty"`
	Critical bool   `toml:"critical" json:"critical"`
	Action   string `toml:"action" json:"action,omitempty"`
}

type TemplateFirewall struct {
	Enabled   *bool    `toml:"enabled" json:"enabled,omitempty"`
	OpenPorts []int    `toml:"open_ports" json:"open_ports,omitempty"`
	Rules     []string `toml:"rules" json:"rules,omitempty"`
}

func LoadTemplate(path string) (ServerTemplate, error) {
	var tpl ServerTemplate
	meta, err := decodeTOMLFile(path, &tpl)
	if err != nil {
		return ServerTemplate{}, fmt.Errorf("decode template %s: %w", path, err)
	}
	// A misspelled key ("enable" for "enabled") would leave a setting out and
	// the template would still report success.
	if unknown := meta.Undecoded(); len(unknown) > 0 {
		names := make([]string, len(unknown))
		for i, key := range unknown {
			names[i] = key.String()
		}
		return ServerTemplate{}, fmt.Errorf("template %s has unknown keys: %s", path, strings.Join(names, ", "))
	}
	return tpl, tpl.Validate()
}

func (t ServerTemplate) Validate() error {
	for _, service := range t.Services {
		if strings.TrimSpace(service.Name) == "" {
			return fmt.Errorf("template service name is required")
		}
		switch strings.TrimSpace(service.Action) {
		case "", "start", "stop", "restart":
		default:
			return fmt.Errorf("unsupported template service action %q for %s", service.Action, service.Name)
		}
	}
	for _, port := range t.Firewall.OpenPorts {
		if port <= 0 || port > 65535 {
			return fmt.Errorf("template port %d is out of range", port)
		}
	}
	return nil
}

// TemplatesPath is the folder with the templates.
func TemplatesPath(configDir string) string { return filepath.Join(configDir, "templates") }

// templatePath is where a template is. Its name is that of its file.
func (a *App) templatePath(name string) (string, error) {
	if err := validateSafeName(name); err != nil {
		return "", fmt.Errorf("invalid template name: %w", err)
	}
	return filepath.Join(TemplatesPath(a.ConfigDir), name), nil
}

// ReadTemplate returns a template by its name.
func (a *App) ReadTemplate(name string) (ServerTemplate, error) {
	path, err := a.templatePath(name)
	if err != nil {
		return ServerTemplate{}, err
	}
	return LoadTemplate(path)
}

// SaveTemplate writes a template.
func (a *App) SaveTemplate(name string, t ServerTemplate) error {
	path, err := a.templatePath(name)
	if err != nil {
		return err
	}
	if err := t.Validate(); err != nil {
		return err
	}
	for _, rule := range t.Firewall.Rules {
		if impact, why := classifyFirewallRule(rule, 0); impact == ruleUnreadable {
			return fmt.Errorf("the rule %q: %s", rule, why)
		}
	}
	var text strings.Builder
	if err := toml.NewEncoder(&text).Encode(t); err != nil {
		return err
	}
	if err := fsx.WritePrivate(path, []byte(text.String())); err != nil {
		return err
	}
	return a.Audit("template.save", name, fmt.Sprintf("services=%d rules=%d ports=%d", len(t.Services), len(t.Firewall.Rules), len(t.Firewall.OpenPorts)))
}

// RemoveTemplate deletes a template. Servers it was applied to stay as they are.
func (a *App) RemoveTemplate(name string) error {
	path, err := a.templatePath(name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return a.Audit("template.remove", name, "")
}

// Commands are what the agent runs for a template, in this order, for the command
// policy.
func (t ServerTemplate) Commands() []string {
	var out []string
	for _, port := range t.Firewall.OpenPorts {
		out = append(out, agentPortCommand(port, true))
	}
	for _, rule := range t.Firewall.Rules {
		out = append(out, agentRuleCommand(rule))
	}
	if t.Firewall.Enabled != nil {
		out = append(out, agentFirewallCommand(*t.Firewall.Enabled))
	}
	for _, service := range t.Services {
		if action := strings.TrimSpace(service.Action); action != "" {
			out = append(out, "systemctl "+action+" "+service.Name)
		}
	}
	return out
}

// ApplyTemplate sets a server up as a template says. confirmed says that somebody
// has agreed to what the command policy asks about.
func (a *App) ApplyTemplate(serverName, templateName string, confirmed bool) error {
	server, err := a.GetServer(serverName)
	if err != nil {
		return err
	}

	tpl, err := a.ReadTemplate(templateName)
	if err != nil {
		return err
	}

	// All of it before anything is changed, so that no half of it is done.
	if err := a.CheckCommands(confirmed, tpl.Commands()...); err != nil {
		return err
	}
	opts := FirewallGuardOptions{Confirmed: confirmed}

	// Firewall first, and within it ports, then rules, then enabling: the
	// agent-lockout gate then sees the ports the template opens (a template
	// that allows the agent port can enable the firewall on a fresh host),
	// and a refusal stops the template before any service was touched.
	for _, port := range tpl.Firewall.OpenPorts {
		if err := a.SetPortGuarded(serverName, port, true, opts); err != nil {
			return err
		}
	}
	for _, rule := range tpl.Firewall.Rules {
		if err := a.AddFirewallRuleGuarded(serverName, rule, opts); err != nil {
			return err
		}
	}
	if tpl.Firewall.Enabled != nil {
		if err := a.SetFirewallGuarded(serverName, *tpl.Firewall.Enabled, opts); err != nil {
			return err
		}
	}

	for _, service := range tpl.Services {
		if err := a.AddService(serverName, service.Name, service.LogPath, service.Critical); err != nil {
			return err
		}
		if action := strings.TrimSpace(service.Action); action != "" {
			if err := a.ControlService(serverName, service.Name, action, confirmed); err != nil {
				return err
			}
		}
	}

	server, err = a.GetServer(serverName)
	if err != nil {
		return err
	}
	server.LastTemplate = templateName
	server.OpenPorts = uniqueSortedPorts(server.OpenPorts)
	if err := a.SaveServer(server); err != nil {
		return err
	}
	return a.AuditLog.Append(logs.AuditEntry{
		Action:   "template.apply",
		Target:   serverName,
		Operator: a.operator(),
		Details:  fmt.Sprintf("%s services=%d rules=%d ports=%d", templateName, len(tpl.Services), len(tpl.Firewall.Rules), len(tpl.Firewall.OpenPorts)),
	})
}

func uniqueSortedPorts(values []int) []int {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[int]struct{}, len(values))
	out := make([]int, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	slices.Sort(out)
	return out
}
