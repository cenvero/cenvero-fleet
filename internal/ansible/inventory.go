// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package ansible

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cenvero/fleet/internal/core"
	"github.com/cenvero/fleet/internal/transport"
)

// GroupsTag is the server tag whose value names Ansible groups directly:
// `fleet tag web-01 ansible_groups=webservers+eu`.
const GroupsTag = "ansible_groups"

// InventoryServer is what Ansible is told about one server.
type InventoryServer struct {
	Name   string         `json:"name"`
	Groups []string       `json:"groups"`
	Vars   map[string]any `json:"vars"`

	tags map[string]string // all of them, for what an approval covers
}

// InventoryGroup is a group and its servers.
type InventoryGroup struct {
	Name    string   `json:"name"`
	Servers []string `json:"servers"`
}

// Unsupported is a server that cannot run playbooks, and why.
type Unsupported struct {
	Server string `json:"server"`
	Reason string `json:"reason"`
}

// Inventory is the part of the fleet a run is about.
type Inventory struct {
	Servers     []InventoryServer `json:"servers"`
	Groups      []InventoryGroup  `json:"groups"`
	Unsupported []Unsupported     `json:"unsupported"`

	// hosts maps every name the ssh program may be given to its server: the
	// servers' names, and their addresses where only one of them has it.
	hosts map[string]string
}

// ResolveServers picks the servers of a request, sorted.
func ResolveServers(app *core.App, req Request) ([]string, error) {
	records, err := app.ListServersStrict()
	if err != nil {
		return nil, err
	}
	known := make([]string, 0, len(records))
	for _, record := range records {
		known = append(known, record.Name)
	}
	ways := 0
	for _, given := range []bool{len(req.Servers) > 0, strings.TrimSpace(req.Group) != "", req.All} {
		if given {
			ways++
		}
	}
	switch {
	case ways == 0:
		return nil, errors.New("say which servers this is for: name them, give a tag expression, or ask for all of them")
	case ways > 1:
		return nil, errors.New("name servers, give a tag expression, or ask for all servers, but only one of these")
	}
	var names []string
	switch {
	case req.All:
		names = known
	case len(req.Servers) > 0:
		for _, name := range req.Servers {
			if !slices.Contains(known, name) {
				return nil, fmt.Errorf("unknown server %q", name)
			}
			names = append(names, name)
		}
	default:
		if names, err = core.NewTagStore(app.ConfigDir).ServersMatching(req.Group, known); err != nil {
			return nil, err
		}
	}
	if len(names) == 0 {
		return nil, errors.New("no servers match")
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// BuildInventory describes the named servers to Ansible.
func BuildInventory(app *core.App, names []string) (Inventory, error) {
	inv := Inventory{Servers: []InventoryServer{}, Groups: []InventoryGroup{}, Unsupported: []Unsupported{}, hosts: map[string]string{}}
	tags := core.NewTagStore(app.ConfigDir).AllTags()
	groups := map[string][]string{}
	byAddress := map[string][]string{}
	for _, name := range names {
		record, err := app.GetServer(name)
		if err != nil {
			return Inventory{}, err
		}
		mode := app.ServerMode(record)
		server := InventoryServer{Name: name, Groups: tagGroups(tags[name]), Vars: map[string]any{"fleet_mode": string(mode)}}
		if server.tags = tags[name]; len(server.tags) > 0 {
			if told := plainKeys(server.tags); len(told) > 0 {
				server.Vars["fleet_tags"] = told
			}
		}
		if record.Observed.OS != "" {
			server.Vars["fleet_os"] = record.Observed.OS
		}
		if strings.EqualFold(record.Observed.OS, "windows") {
			// The agent runs commands with cmd.exe, as OpenSSH on Windows does.
			server.Vars["ansible_shell_type"] = "cmd"
		}
		if mode == transport.ModeDirect && record.Address != "" {
			byAddress[record.Address] = append(byAddress[record.Address], name)
		}
		for _, group := range server.Groups {
			groups[group] = append(groups[group], name)
		}
		if reason := core.ExecStreamSupport(record, mode); reason != "" {
			inv.Unsupported = append(inv.Unsupported, Unsupported{Server: name, Reason: reason})
		}
		inv.hosts[name] = name
		inv.Servers = append(inv.Servers, server)
	}
	// Playbooks and templates use ansible_host as the server's address. The
	// ssh program gets it in place of the name, so it is given only where it
	// says which server is meant.
	for address, owners := range byAddress {
		if _, isName := inv.hosts[address]; len(owners) != 1 || isName {
			continue
		}
		inv.hosts[address] = owners[0]
		for i := range inv.Servers {
			if inv.Servers[i].Name == owners[0] {
				inv.Servers[i].Vars["ansible_host"] = address
			}
		}
	}
	for name, servers := range groups {
		if inv.hosts[name] != "" {
			continue // a server has this name; Ansible does not allow both
		}
		inv.Groups = append(inv.Groups, InventoryGroup{Name: name, Servers: servers})
	}
	slices.SortFunc(inv.Groups, func(a, b InventoryGroup) int { return strings.Compare(a.Name, b.Name) })
	return inv, nil
}

// covered adds the servers' tags to the digest of a project: they decide which
// groups the servers are in, and playbooks can read them.
func (inv Inventory) covered(digest string) string {
	parts := []string{digest}
	for _, server := range inv.Servers {
		tags, _ := json.Marshal(server.tags) // its keys are sorted
		parts = append(parts, server.Name, string(tags))
	}
	return hashStrings(parts...)
}

// tagGroups are the groups a server's tags put it in: key_value for each tag,
// and the ones GroupsTag names.
func tagGroups(tags map[string]string) []string {
	groups := []string{}
	add := func(name string) {
		if name = groupName(name); name != "" && !slices.Contains(groups, name) {
			groups = append(groups, name)
		}
	}
	for key, value := range tags {
		if key != GroupsTag {
			add(key + "_" + value)
			continue
		}
		for _, name := range strings.FieldsFunc(value, func(r rune) bool { return strings.ContainsRune("+,; ", r) }) {
			add(name)
		}
	}
	slices.Sort(groups)
	return groups
}

// groupName makes a valid Ansible group name: letters, digits and underscores,
// not starting with a digit. The groups Ansible has itself are not for tags.
func groupName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	switch out := b.String(); {
	case strings.Trim(out, "_") == "", out == "all", out == "ungrouped":
		return ""
	case out[0] >= '0' && out[0] <= '9':
		return "_" + out
	default:
		return out
	}
}

// plainKeys leaves out the tags whose key would mean something to Ansible, in
// JSON or in a template. A value can be marked as text, a key cannot.
func plainKeys(tags map[string]string) map[string]string {
	told := maps.Clone(tags)
	maps.DeleteFunc(told, func(key, _ string) bool {
		return strings.HasPrefix(key, "__") || strings.ContainsAny(key, `{}[]()<>%#$"'\`)
	})
	return told
}

// told are the variables of a server as Ansible gets them. Every text is marked
// the way Ansible's JSON has for it: it is what it is, and never a template.
// Tags and what a server says of itself are data, whatever is in them.
func told(vars map[string]any) map[string]any {
	text := func(s string) any { return map[string]string{"__ansible_unsafe": s} }
	out := make(map[string]any, len(vars))
	for name, value := range vars {
		switch v := value.(type) {
		case string:
			out[name] = text(v)
		case map[string]string:
			marked := make(map[string]any, len(v))
			for key, s := range v {
				marked[key] = text(s)
			}
			out[name] = marked
		default:
			panic(fmt.Sprintf("the variable %s is a %T", name, value)) // Fleet makes no others
		}
	}
	return out
}

// ListJSON is the inventory as Ansible reads it from an inventory program
// called with --list.
func (inv Inventory) ListJSON() []byte {
	type group struct {
		Hosts []string `json:"hosts"`
	}
	doc := map[string]any{}
	all := group{Hosts: []string{}}
	vars := map[string]map[string]any{}
	for _, server := range inv.Servers {
		all.Hosts = append(all.Hosts, server.Name)
		vars[server.Name] = told(server.Vars)
	}
	doc["all"] = all
	for _, g := range inv.Groups {
		doc[g.Name] = group{Hosts: g.Servers}
	}
	// With _meta, Ansible does not call the program once more for each host.
	doc["_meta"] = map[string]any{"hostvars": vars}
	return mustJSON(doc)
}

// HostJSON answers --host.
func (inv Inventory) HostJSON(name string) []byte {
	for _, server := range inv.Servers {
		if server.Name == name {
			return mustJSON(told(server.Vars))
		}
	}
	return []byte("{}")
}
