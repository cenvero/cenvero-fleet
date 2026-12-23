// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package agent

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenvero/fleet/pkg/proto"
	"golang.org/x/crypto/ssh"
)

type AuthorizedKeysManager interface {
	Update(context.Context, proto.AuthorizedKeysPayload) (proto.AuthorizedKeysResult, error)
}

type fileAuthorizedKeysManager struct {
	path string
}

func (s Server) authorizedKeysManager() AuthorizedKeysManager {
	if s.AuthorizedKeysMgr != nil {
		return s.AuthorizedKeysMgr
	}
	return fileAuthorizedKeysManager{path: s.AuthorizedKeysPath}
}

// Update adds and removes keys in the authorized_keys file.
//
// The whole read-edit-write runs under an exclusive lock on
// authorized_keys.lock (a process-wide mutex plus an advisory file lock), so
// two overlapping updates — from two channels, two controllers or two agent
// processes — are applied one after the other and neither can undo the other
// (a removed key coming back, or an added one being lost). The file is then
// replaced atomically.
//
// Every line the update does not remove is written back exactly as it was:
// comments, key options (from=, expiry-time=, restrict, ...), key comments,
// and lines this agent cannot parse. An unparsable line is most likely a key
// of a type newer than this build (a post-quantum key met by an older agent);
// it is skipped for authentication, kept for whoever can read it, and never
// blocks an update.
func (m fileAuthorizedKeysManager) Update(_ context.Context, payload proto.AuthorizedKeysPayload) (proto.AuthorizedKeysResult, error) {
	if strings.TrimSpace(m.path) == "" {
		return proto.AuthorizedKeysResult{}, &RPCError{
			Code:    "missing_authorized_keys_path",
			Message: "authorized keys path is required",
		}
	}
	if err := os.MkdirAll(filepath.Dir(m.path), 0o750); err != nil {
		return proto.AuthorizedKeysResult{}, &RPCError{
			Code:    "authorized_keys_directory_failed",
			Message: err.Error(),
		}
	}

	var result proto.AuthorizedKeysResult
	err := withAgentFileLock(m.path, func() error {
		var updateErr error
		result, updateErr = m.updateLocked(payload)
		return updateErr
	})
	if err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) {
			return proto.AuthorizedKeysResult{}, err
		}
		return proto.AuthorizedKeysResult{}, &RPCError{Code: "authorized_keys_write_failed", Message: err.Error()}
	}
	return result, nil
}

// updateLocked is Update's read-edit-write. The caller holds the file lock.
func (m fileAuthorizedKeysManager) updateLocked(payload proto.AuthorizedKeysPayload) (proto.AuthorizedKeysResult, error) {
	data, mode, err := readAuthorizedKeysFile(m.path)
	if err != nil {
		return proto.AuthorizedKeysResult{}, err
	}

	removeSet := make(map[string]struct{}, len(payload.RemoveKeys))
	for _, key := range payload.RemoveKeys {
		pub, _, err := parseAuthorizedKeyLine(key)
		if err != nil {
			return proto.AuthorizedKeysResult{}, err
		}
		removeSet[string(pub.Marshal())] = struct{}{}
	}

	lines := splitAuthorizedKeysLines(data)
	kept := make([]authorizedKeysLine, 0, len(lines)+len(payload.AddKeys))
	present := make(map[string]struct{}, len(lines))
	seenLine := make(map[string]struct{}, len(lines))
	for _, line := range lines {
		if line.key != nil {
			blob := string(line.key.Marshal())
			if _, remove := removeSet[blob]; remove {
				continue
			}
			text := strings.TrimSpace(line.raw)
			if _, duplicate := seenLine[text]; duplicate {
				continue // the very same line twice: keep the first
			}
			seenLine[text] = struct{}{}
			present[blob] = struct{}{}
		}
		kept = append(kept, line)
	}

	for _, key := range payload.AddKeys {
		pub, canonical, err := parseAuthorizedKeyLine(key)
		if err != nil {
			return proto.AuthorizedKeysResult{}, err
		}
		blob := string(pub.Marshal())
		if _, exists := present[blob]; exists {
			// Already authorised; its line, with any options, stays as it is.
			continue
		}
		present[blob] = struct{}{}
		kept = append(kept, authorizedKeysLine{raw: canonical, key: pub})
	}

	keys := make([]string, 0, len(kept))
	usable := 0
	var out strings.Builder
	for _, line := range kept {
		out.WriteString(line.raw)
		out.WriteByte('\n')
		if line.key == nil {
			continue
		}
		keys = append(keys, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(line.key))))
		if _, err := authorizedKeyRestrictions(line); err == nil {
			usable++
		}
	}
	if usable == 0 {
		return proto.AuthorizedKeysResult{}, &RPCError{
			Code:    "invalid_authorized_keys",
			Message: "authorized keys cannot be empty: the update would leave no key this agent accepts",
		}
	}

	content := out.String()
	if content == string(data) && mode == trustFileMode(mode) {
		return proto.AuthorizedKeysResult{Keys: keys}, nil
	}
	if err := writeFileAtomic(m.path, []byte(content), trustFileMode(mode)); err != nil {
		return proto.AuthorizedKeysResult{}, &RPCError{
			Code:    "authorized_keys_write_failed",
			Message: err.Error(),
		}
	}
	return proto.AuthorizedKeysResult{Keys: keys}, nil
}

func readAuthorizedKeysFile(path string) ([]byte, os.FileMode, error) {
	mode := os.FileMode(0)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	data, err := os.ReadFile(path) // #nosec G304 -- path is an explicit agent configuration file and contents are strictly validated
	switch {
	case err == nil:
		return data, mode, nil
	case os.IsNotExist(err):
		return nil, mode, nil
	default:
		return nil, mode, &RPCError{
			Code:    "authorized_keys_read_failed",
			Message: err.Error(),
		}
	}
}

func canonicalAuthorizedKey(line string) (string, error) {
	_, canonical, err := parseAuthorizedKeyLine(line)
	return canonical, err
}

// authorizedKeysLine is one line of an authorized_keys file.
type authorizedKeysLine struct {
	raw    string // as written, without its line ending
	number int    // 1-based; 0 for a line an update is adding
	// key and options are set when the line holds a key this build can
	// parse; key is nil for a blank line, a comment, or an unparsable line.
	key     ssh.PublicKey
	options []string
}

func splitAuthorizedKeysLines(data []byte) []authorizedKeysLine {
	text := string(data)
	if text == "" {
		return nil
	}
	parts := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	lines := make([]authorizedKeysLine, 0, len(parts))
	for i, part := range parts {
		line := authorizedKeysLine{raw: strings.TrimSuffix(part, "\r"), number: i + 1}
		trimmed := strings.TrimSpace(line.raw)
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			if pub, _, options, _, err := ssh.ParseAuthorizedKey([]byte(trimmed)); err == nil {
				line.key, line.options = pub, options
			}
		}
		lines = append(lines, line)
	}
	return lines
}

// keyRestrictions are the authorized_keys options this agent enforces for a
// key line.
type keyRestrictions struct {
	from             []sourcePattern // empty: any source address
	expires          time.Time       // zero: never
	noPortForwarding bool            // refuse direct-tcpip (fleet tunnel)
	noPTY            bool            // refuse fleet-shell (interactive sessions)
}

type sourcePattern struct {
	negate  bool
	network *net.IPNet
}

// authorizedKeyRestrictions reads the options of a key line. A key whose
// options this agent cannot honour is refused outright (the error says why)
// rather than accepted with its restriction silently dropped.
//
// Enforced: from= (literal addresses and CIDR blocks, '!' negation),
// expiry-time=, restrict, no-port-forwarding / port-forwarding, no-pty / pty.
// Accepted as no-ops because the agent offers none of these features:
// no-agent-forwarding, no-X11-forwarding, no-user-rc and their positive forms.
// Everything else — command=, cert-authority, permitopen=, permitlisten=,
// environment=, principals=, tunnel=, host-name patterns in from=, and any
// option this build does not know — refuses the key. So does a certificate.
func authorizedKeyRestrictions(line authorizedKeysLine) (keyRestrictions, error) {
	var r keyRestrictions
	if _, isCert := line.key.(*ssh.Certificate); isCert {
		return r, errors.New("certificate keys are not supported (their validity, principals and signer would not be checked)")
	}
	for _, option := range line.options {
		name, value, hasValue := strings.Cut(option, "=")
		name = strings.ToLower(strings.TrimSpace(name))
		value = unquoteKeyOption(value)
		switch {
		case !hasValue && name == "restrict":
			r.noPortForwarding, r.noPTY = true, true
		case !hasValue && name == "no-port-forwarding":
			r.noPortForwarding = true
		case !hasValue && name == "port-forwarding":
			r.noPortForwarding = false
		case !hasValue && name == "no-pty":
			r.noPTY = true
		case !hasValue && name == "pty":
			r.noPTY = false
		case !hasValue && (name == "no-agent-forwarding" || name == "agent-forwarding" ||
			name == "no-x11-forwarding" || name == "x11-forwarding" ||
			name == "no-user-rc" || name == "user-rc"):
			// The agent has no agent forwarding, X11 or rc files to restrict.
		case hasValue && name == "from":
			patterns, err := parseSourcePatterns(value)
			if err != nil {
				return r, err
			}
			r.from = append(r.from, patterns...)
		case hasValue && name == "expiry-time":
			expires, err := parseKeyExpiry(value)
			if err != nil {
				return r, err
			}
			if r.expires.IsZero() || expires.Before(r.expires) {
				r.expires = expires
			}
		default:
			return r, fmt.Errorf("option %q is not supported by fleet-agent", name)
		}
	}
	return r, nil
}

func unquoteKeyOption(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		value = value[1 : len(value)-1]
	}
	return strings.ReplaceAll(value, `\"`, `"`)
}

// parseSourcePatterns reads a from= list. Only literal IP addresses and CIDR
// blocks are accepted: the agent does no reverse DNS, so a host-name or
// wildcard pattern could never be checked and refuses the key instead.
func parseSourcePatterns(value string) ([]sourcePattern, error) {
	var patterns []sourcePattern
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		negate := strings.HasPrefix(item, "!")
		item = strings.TrimPrefix(item, "!")
		if item == "" {
			return nil, errors.New(`from= holds an empty pattern`)
		}
		var network *net.IPNet
		if strings.Contains(item, "/") {
			_, parsed, err := net.ParseCIDR(item)
			if err != nil {
				return nil, fmt.Errorf("from= pattern %q is not an address or CIDR block", item)
			}
			network = parsed
		} else {
			ip := net.ParseIP(item)
			if ip == nil {
				return nil, fmt.Errorf("from= pattern %q is not an address or CIDR block (host names and wildcards are not supported)", item)
			}
			bits := 8 * net.IPv6len
			if v4 := ip.To4(); v4 != nil {
				ip, bits = v4, 8*net.IPv4len
			}
			network = &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}
		}
		patterns = append(patterns, sourcePattern{negate: negate, network: network})
	}
	return patterns, nil
}

// parseKeyExpiry reads an OpenSSH expiry-time: YYYYMMDD[HHMM[SS]], in local
// time unless it ends in Z (UTC).
func parseKeyExpiry(value string) (time.Time, error) {
	loc := time.Local
	if strings.HasSuffix(value, "Z") || strings.HasSuffix(value, "z") {
		loc, value = time.UTC, value[:len(value)-1]
	}
	var layout string
	switch len(value) {
	case 8:
		layout = "20060102"
	case 12:
		layout = "200601021504"
	case 14:
		layout = "20060102150405"
	default:
		return time.Time{}, fmt.Errorf("expiry-time %q is not YYYYMMDD[HHMM[SS]][Z]", value)
	}
	if _, err := strconv.ParseUint(value, 10, 64); err != nil {
		return time.Time{}, fmt.Errorf("expiry-time %q is not YYYYMMDD[HHMM[SS]][Z]", value)
	}
	expires, err := time.ParseInLocation(layout, value, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("expiry-time %q: %w", value, err)
	}
	return expires, nil
}

// permits reports why a connection from remote at now may not use the key,
// or nil when it may.
func (r keyRestrictions) permits(remote net.Addr, now time.Time) error {
	if !r.expires.IsZero() && !now.Before(r.expires) {
		return fmt.Errorf("key expired at %s", r.expires.Format(time.RFC3339))
	}
	if len(r.from) == 0 {
		return nil
	}
	ip := remoteIP(remote)
	if ip == nil {
		return errors.New("key is restricted by from= and the source address is unknown")
	}
	matched := false
	for _, pattern := range r.from {
		if !pattern.network.Contains(ip) {
			continue
		}
		if pattern.negate {
			return fmt.Errorf("source address %s is excluded by from=", ip)
		}
		matched = true
	}
	if !matched {
		return fmt.Errorf("source address %s is not allowed by from=", ip)
	}
	return nil
}

func remoteIP(addr net.Addr) net.IP {
	if addr == nil {
		return nil
	}
	if tcp, ok := addr.(*net.TCPAddr); ok {
		return tcp.IP
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		host = addr.String()
	}
	return net.ParseIP(strings.Trim(host, "[]"))
}

// authorizedKeyGrant is one usable key line.
type authorizedKeyGrant struct {
	key          ssh.PublicKey
	restrictions keyRestrictions
}

// authorizedKeysWarnings receives one line per refused key line, once per
// change of the file. A variable so tests can capture it.
var authorizedKeysWarnings io.Writer = os.Stderr

var authorizedKeysWarned struct {
	sync.Mutex
	digest map[string][sha256.Size]byte // path -> digest of the content last warned about
}

// loadAuthorizedKeyGrants reads path and returns its usable key lines by key
// blob, in file order. Unparsable lines are skipped (one bad entry must not
// block the keys that follow it); lines whose options cannot be honoured are
// refused and reported on authorizedKeysWarnings.
func loadAuthorizedKeyGrants(path string) (map[string][]authorizedKeyGrant, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- path is an explicit agent configuration file and contents are strictly validated
	if os.IsNotExist(err) {
		// File not yet written (e.g. install race). Return empty set — connections
		// will be denied but the service keeps running and will succeed once the
		// file is in place.
		return map[string][]authorizedKeyGrant{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read authorized keys %s: %w", path, err)
	}
	grants := make(map[string][]authorizedKeyGrant)
	var refused []string
	for _, line := range splitAuthorizedKeysLines(data) {
		if line.key == nil {
			continue
		}
		restrictions, err := authorizedKeyRestrictions(line)
		if err != nil {
			refused = append(refused, fmt.Sprintf("fleet-agent: %s line %d: key %s refused: %v", path, line.number, ssh.FingerprintSHA256(line.key), err))
			continue
		}
		blob := string(line.key.Marshal())
		grants[blob] = append(grants[blob], authorizedKeyGrant{key: line.key, restrictions: restrictions})
	}
	warnRefusedAuthorizedKeys(path, data, refused)
	return grants, nil
}

// warnRefusedAuthorizedKeys logs refused lines once per content of the file:
// the file is read on every handshake, unauthenticated ones included.
func warnRefusedAuthorizedKeys(path string, data []byte, refused []string) {
	digest := sha256.Sum256(data)
	authorizedKeysWarned.Lock()
	defer authorizedKeysWarned.Unlock()
	if authorizedKeysWarned.digest == nil {
		authorizedKeysWarned.digest = make(map[string][sha256.Size]byte)
	}
	if last, ok := authorizedKeysWarned.digest[path]; ok && last == digest {
		return
	}
	authorizedKeysWarned.digest[path] = digest
	for _, line := range refused {
		fmt.Fprintln(authorizedKeysWarnings, line)
	}
}

// loadAuthorizedKeys returns the blobs of the keys path authorises under some
// conditions (see loadAuthorizedKeyGrants).
func loadAuthorizedKeys(path string) (map[string]struct{}, error) {
	grants, err := loadAuthorizedKeyGrants(path)
	if err != nil {
		return nil, err
	}
	keys := make(map[string]struct{}, len(grants))
	for blob := range grants {
		keys[blob] = struct{}{}
	}
	return keys, nil
}

// Permissions extensions carrying a key's restrictions to the channel loop.
const (
	permKeyFingerprint    = "key_fp"
	permNoPortForwarding  = "fleet-no-port-forwarding"
	permNoPTY             = "fleet-no-pty"
	permExpiresUnixSecond = "fleet-expires"
)

// authorizePublicKey is the direct-mode PublicKeyCallback: key must be on a
// line of path whose options allow this connection now. The first such line
// decides the connection's restrictions, as in OpenSSH.
func authorizePublicKey(path string, conn ssh.ConnMetadata, key ssh.PublicKey, now time.Time) (*ssh.Permissions, error) {
	grants, err := loadAuthorizedKeyGrants(path)
	if err != nil {
		return nil, fmt.Errorf("authorized keys unavailable: %w", err)
	}
	var refusal error
	for _, grant := range grants[string(key.Marshal())] {
		if err := grant.restrictions.permits(conn.RemoteAddr(), now); err != nil {
			refusal = err
			continue
		}
		extensions := map[string]string{
			"user":             conn.User(),
			permKeyFingerprint: ssh.FingerprintSHA256(key),
		}
		if grant.restrictions.noPortForwarding {
			extensions[permNoPortForwarding] = "yes"
		}
		if grant.restrictions.noPTY {
			extensions[permNoPTY] = "yes"
		}
		if !grant.restrictions.expires.IsZero() {
			extensions[permExpiresUnixSecond] = strconv.FormatInt(grant.restrictions.expires.Unix(), 10)
		}
		return &ssh.Permissions{Extensions: extensions}, nil
	}
	if refusal != nil {
		return nil, fmt.Errorf("public key for %s not accepted: %w", conn.User(), refusal)
	}
	return nil, fmt.Errorf("unauthorized public key for %s", conn.User())
}

// liveDirectConn is an authenticated direct-mode connection.
type liveDirectConn struct {
	conn        io.Closer
	path        string // the authorized_keys file it was authenticated against
	fingerprint string // of the key it was authenticated with
	remote      net.Addr
}

var liveDirectConns = struct {
	sync.Mutex
	set map[*liveDirectConn]struct{}
}{set: make(map[*liveDirectConn]struct{})}

// trackDirectConn records c until the returned function is called.
func trackDirectConn(c *liveDirectConn) (untrack func()) {
	liveDirectConns.Lock()
	liveDirectConns.set[c] = struct{}{}
	liveDirectConns.Unlock()
	return func() {
		liveDirectConns.Lock()
		delete(liveDirectConns.set, c)
		liveDirectConns.Unlock()
	}
}

// endKeySessions ends the persistent shells of the key with this fingerprint and
// returns how many there were. It is set where the agent has such shells.
var endKeySessions = func(fingerprint string) int { return 0 }

// endRemovedKeySessions ends the shells that were opened with a key in removed
// which path no longer lists. They outlive their connection, waiting for a
// reconnect that can no longer happen, with whatever runs in them.
func endRemovedKeySessions(path string, removed []string) {
	if len(removed) == 0 || strings.TrimSpace(path) == "" {
		return
	}
	keys, err := loadAuthorizedKeys(path)
	if err != nil {
		return // as in closeRevokedDirectConns
	}
	for _, line := range removed {
		pub, _, err := parseAuthorizedKeyLine(line)
		if err != nil {
			continue
		}
		if _, listed := keys[string(pub.Marshal())]; listed {
			continue
		}
		if n := endKeySessions(ssh.FingerprintSHA256(pub)); n > 0 {
			agentEvents.event("ended %d shells of the removed key %s", n, ssh.FingerprintSHA256(pub))
		}
	}
}

// closeRevokedDirectConns closes every live connection authenticated against
// path whose key the file no longer authorises for it at now: the key was
// removed, or its line now refuses this source or has expired. It returns how
// many it closed. When the file cannot be read nothing is closed: an
// unreadable file is not a revocation.
func closeRevokedDirectConns(path string, now time.Time) int {
	if strings.TrimSpace(path) == "" {
		return 0
	}
	grants, err := loadAuthorizedKeyGrants(path)
	if err != nil {
		return 0
	}
	byFingerprint := make(map[string][]keyRestrictions, len(grants))
	for _, list := range grants {
		for _, grant := range list {
			fp := ssh.FingerprintSHA256(grant.key)
			byFingerprint[fp] = append(byFingerprint[fp], grant.restrictions)
		}
	}
	var revoked []*liveDirectConn
	liveDirectConns.Lock()
	for c := range liveDirectConns.set {
		if c.path != path {
			continue
		}
		allowed := false
		for _, restrictions := range byFingerprint[c.fingerprint] {
			if restrictions.permits(c.remote, now) == nil {
				allowed = true
				break
			}
		}
		if !allowed {
			revoked = append(revoked, c)
		}
	}
	liveDirectConns.Unlock()
	for _, c := range revoked {
		_ = c.conn.Close()
	}
	return len(revoked)
}
