// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package store

import (
	"net"
	"net/url"
	"os"
	"strings"
)

// PlaintextPossible reports whether the connection to the configured database
// can cross a network unencrypted: the server is on another machine and the
// DSN does not require TLS (the MySQL driver's default is no TLS, Postgres'
// is to try it and go on without). A DSN it cannot read is not reported; the
// driver explains what is wrong with it.
func (c DatabaseConfig) PlaintextPossible() bool {
	switch c.Backend {
	case BackendPostgres:
		return postgresPlaintextPossible(c.Postgres.DSN, os.Getenv)
	case BackendMySQL:
		return mysqlPlaintextPossible(c.MySQL.DSN)
	case BackendMariaDB:
		return mysqlPlaintextPossible(c.MariaDB.DSN)
	default:
		return false
	}
}

// postgresPlaintextPossible reads the DSN as pgx does: a URL or "key=value"
// pairs, with the libpq environment variables for what it leaves out.
func postgresPlaintextPossible(dsn string, getenv func(string) string) bool {
	var hosts, mode string
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return false
		}
		hosts, mode = u.Host, u.Query().Get("sslmode")
		if h := u.Query().Get("host"); h != "" {
			hosts = h
		}
	} else {
		values := keywordValues(dsn)
		hosts, mode = values["host"], values["sslmode"]
	}
	if hosts == "" {
		hosts = getenv("PGHOST")
	}
	if mode == "" {
		mode = getenv("PGSSLMODE")
	}
	switch mode {
	case "require", "verify-ca", "verify-full":
		return false
	}
	for host := range strings.SplitSeq(hosts, ",") {
		if !localDatabaseHost(host) {
			return true
		}
	}
	return false
}

// keywordValues parses a libpq "key=value key='quoted value'" string.
func keywordValues(s string) map[string]string {
	values := map[string]string{}
	for {
		key, rest, found := strings.Cut(s, "=")
		if !found {
			return values
		}
		rest = strings.TrimLeft(rest, " \t\r\n")
		quoted := strings.HasPrefix(rest, "'")
		if quoted {
			rest = rest[1:]
		}
		var value strings.Builder
		i := 0
		for ; i < len(rest); i++ {
			c := rest[i]
			if quoted && c == '\'' || !quoted && strings.IndexByte(" \t\r\n", c) >= 0 {
				i++
				break
			}
			if c == '\\' && i+1 < len(rest) {
				i++
				c = rest[i]
			}
			value.WriteByte(c)
		}
		values[strings.TrimSpace(key)] = value.String()
		s = rest[i:]
	}
}

// mysqlPlaintextPossible reads [user[:password]@][net[(addr)]]/dbname[?params]
// as the MySQL driver does. tls=preferred goes on without TLS when the server
// does not offer it.
func mysqlPlaintextPossible(dsn string) bool {
	slash := strings.LastIndexByte(dsn, '/')
	if slash < 0 {
		return false
	}
	address := dsn[:slash]
	address = address[strings.LastIndexByte(address, '@')+1:]
	network, host, _ := strings.Cut(address, "(")
	if network == "unix" || localDatabaseHost(strings.TrimSuffix(host, ")")) {
		return false
	}
	_, params, _ := strings.Cut(dsn[slash:], "?")
	mode := ""
	for param := range strings.SplitSeq(params, "&") {
		if value, ok := strings.CutPrefix(param, "tls="); ok {
			mode = value
		}
	}
	switch strings.ToLower(mode) {
	case "", "0", "false", "preferred":
		return true
	}
	return false
}

// localDatabaseHost reports whether host (with or without a port) is this
// machine: nothing (the drivers' default), a socket path, or loopback.
func localDatabaseHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "" || strings.EqualFold(host, "localhost") || host[0] == '/' || host[0] == '@' {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
