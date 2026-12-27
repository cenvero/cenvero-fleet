// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package appfeatures

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cenvero/fleet/internal/appapi"
	"github.com/cenvero/fleet/internal/core"
)

// inventoryRow is what is known about a server. What is not known is left out.
type inventoryRow struct {
	Server        string            `json:"server"`
	Hostname      string            `json:"hostname,omitempty"`
	OS            string            `json:"os,omitempty"`
	OSVersion     string            `json:"os_version,omitempty"`
	Arch          string            `json:"arch,omitempty"`
	CPUCount      int               `json:"cpu_count,omitempty"`
	MemoryBytes   int64             `json:"memory_bytes,omitempty"`
	DiskBytes     int64             `json:"disk_bytes,omitempty"`
	DiskUsedBytes int64             `json:"disk_used_bytes,omitempty"`
	PublicIPs     []string          `json:"public_ips,omitempty"`
	PrivateIPs    []string          `json:"private_ips,omitempty"`
	ListenPorts   []int             `json:"listen_ports,omitempty"`
	Services      []string          `json:"services,omitempty"`
	AgentPort     int               `json:"agent_port,omitempty"`
	AgentVersion  string            `json:"agent_version,omitempty"`
	Tags          map[string]string `json:"tags,omitempty"`
	AsOf          time.Time         `json:"as_of,omitzero"`
	Error         string            `json:"error,omitempty"`
}

func inventoryFeature() appapi.Extension {
	var items *asked[core.InventoryItem]
	return appapi.Extension{
		Feature: "inventory",
		Register: func(r *appapi.Registrar) error {
			app := r.App()
			items = newAsked(r.Context(), "", func(ctx context.Context, server core.ServerRecord) (core.InventoryItem, error) {
				item := app.ProbeInventory(ctx, server)
				if !item.Reachable {
					return core.InventoryItem{}, errors.New(item.Error)
				}
				return item, nil
			}, noAnswer(r), func() { r.Notify("inventory") })
			// The answers are kept where `fleet inventory` keeps them.
			items.keep = func(rows map[string]answer[core.InventoryItem]) {
				_ = core.UpdateInventory(app.ConfigDir, func(inv core.Inventory) core.Inventory {
					fresh := core.Inventory{SchemaVersion: core.InventorySchemaVersion, GeneratedAt: time.Now().UTC()}
					had := map[string]time.Time{}
					for _, item := range inv.Items {
						had[item.Server] = item.ProbedAt
					}
					for _, row := range rows {
						if !row.AsOf.IsZero() && row.Value.ProbedAt.After(had[row.Value.Server]) {
							fresh.Items = append(fresh.Items, row.Value)
						}
					}
					if servers, err := app.ListServers(); err == nil {
						return core.PruneInventory(core.MergeInventory(inv, fresh), servers)
					}
					return core.MergeInventory(inv, fresh)
				})
			}
			r.Watch("inventory", core.InventoryPath(app.ConfigDir), core.TagsPath(app.ConfigDir))
			r.WatchNames("inventory", core.ServersPath(app.ConfigDir))
			rows := func(servers []core.ServerRecord) []inventoryRow {
				// A cache that is missing or broken is made anew.
				if inv, err := core.LoadInventory(app.ConfigDir); err == nil {
					for _, item := range inv.Items {
						if item.Reachable {
							items.offer(item.Server, item, item.ProbedAt)
						}
					}
				}
				known, tags := items.all(), core.NewTagStore(app.ConfigDir).AllTags()
				out := make([]inventoryRow, len(servers))
				for i, server := range servers {
					out[i] = inventoryOf(server, known[server.Name], tags[server.Name])
				}
				sort.Slice(out, func(a, b int) bool { return out[a].Server < out[b].Server })
				return out
			}
			list := func(w http.ResponseWriter, servers []core.ServerRecord, age time.Duration) {
				rows(nil) // so that nothing is asked for that `fleet inventory` has just found out
				items.refresh(servers, age)
				asking := items.asking(servers)
				appapi.WriteJSON(w, map[string]any{"servers": rows(servers), "refreshing": asking})
			}
			r.Handle(http.MethodGet, "/list", func(w http.ResponseWriter, req *http.Request) {
				if servers, found := serversOf(r, w, req); found {
					list(w, servers, ageOf(req))
				}
			})
			r.Handle(http.MethodPost, "/refresh", func(w http.ResponseWriter, req *http.Request) {
				if servers, found := serversOf(r, w, req); found {
					list(w, servers, 0)
				}
			})
			r.Handle(http.MethodGet, "/export", func(w http.ResponseWriter, req *http.Request) {
				format := req.URL.Query().Get("format")
				if format != "csv" && format != "json" {
					badRequest(w, "format must be csv or json")
					return
				}
				servers, found := serversOf(r, w, req)
				if !found {
					return
				}
				w.Header().Set("Content-Disposition", `attachment; filename="servers-`+time.Now().Format("2006-01-02")+"."+format+`"`)
				if format == "json" {
					w.Header().Set("Content-Type", "application/json")
					e := json.NewEncoder(w)
					e.SetIndent("", "  ")
					_ = e.Encode(map[string]any{"servers": rows(servers)})
					return
				}
				w.Header().Set("Content-Type", "text/csv; charset=utf-8")
				_ = writeInventoryCSV(csv.NewWriter(w), rows(servers))
			})
			return nil
		},
		Close: func() {
			if items != nil {
				items.wait()
			}
		},
	}
}

func inventoryOf(server core.ServerRecord, known answer[core.InventoryItem], tags map[string]string) inventoryRow {
	item := known.Value
	row := inventoryRow{Server: server.Name, Hostname: item.Hostname, OS: item.OS, OSVersion: item.OSVersion, Arch: item.Arch, CPUCount: item.CPUCount,
		MemoryBytes: item.MemoryBytes, DiskBytes: item.DiskBytes, DiskUsedBytes: item.DiskUsedBytes, PublicIPs: item.PublicIPs, PrivateIPs: item.PrivateIPs,
		ListenPorts: item.ListenPorts, Services: item.Services, AgentVersion: server.Observed.AgentVersion, Tags: tags, AsOf: known.AsOf, Error: known.Error}
	if server.Mode != "reverse" {
		row.AgentPort = server.Port
	}
	if known.AsOf.IsZero() { // what fleet knows without asking
		row.Hostname, row.OS, row.Arch = server.Observed.NodeName, server.Observed.OS, server.Observed.Arch
	}
	return row
}

func writeInventoryCSV(w *csv.Writer, rows []inventoryRow) error {
	number := func(n int64) string {
		if n == 0 {
			return ""
		}
		return strconv.FormatInt(n, 10)
	}
	_ = w.Write([]string{"server", "hostname", "os", "os_version", "arch", "cpu_count", "memory_bytes", "disk_bytes", "disk_used_bytes", "public_ips", "private_ips", "listen_ports", "services", "agent_port", "agent_version", "tags", "as_of", "error"})
	for _, row := range rows {
		ports := make([]string, len(row.ListenPorts))
		for i, port := range row.ListenPorts {
			ports[i] = strconv.Itoa(port)
		}
		var tags []string
		for key, value := range row.Tags {
			tags = append(tags, key+"="+value)
		}
		slices.Sort(tags)
		at := ""
		if !row.AsOf.IsZero() {
			at = row.AsOf.Format(time.RFC3339)
		}
		cells := []string{row.Server, row.Hostname, row.OS, row.OSVersion, row.Arch, number(int64(row.CPUCount)), number(row.MemoryBytes), number(row.DiskBytes), number(row.DiskUsedBytes),
			strings.Join(row.PublicIPs, " "), strings.Join(row.PrivateIPs, " "), strings.Join(ports, " "), strings.Join(row.Services, " "), number(int64(row.AgentPort)), row.AgentVersion, strings.Join(tags, " "), at, row.Error}
		for i := range cells {
			cells[i] = plainCell(cells[i])
		}
		_ = w.Write(cells)
	}
	w.Flush()
	return w.Error()
}

// plainCell keeps a spreadsheet from taking what a server says for a formula.
func plainCell(text string) string {
	if text != "" && strings.ContainsRune("=+-@\t\r", rune(text[0])) {
		return "'" + text
	}
	return text
}
