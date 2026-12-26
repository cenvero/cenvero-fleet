// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

// Command releasesign makes and checks the post-quantum (ML-DSA-87) release
// signatures that sit next to the minisign ones: <file>.mldsa87.sig, in the
// format documented in internal/update/pq_signature.go. It is a release tool
// only: .goreleaser.yml builds and ships cmd/fleet and cmd/fleet-agent, never
// this program.
//
//	releasesign keygen -out FILE [-status current|next-reserved]
//	    Write a new private key to FILE (created with mode 0600, never
//	    overwritten) and print the TrustedKey line to paste into
//	    trustedMLDSA87Keys in internal/update/signing_key.go. The private key
//	    is never printed.
//	releasesign sign (-key-file FILE | -key-env NAME) -purpose PURPOSE [-name NAME] [-out SIG] FILE
//	    Sign FILE. PURPOSE is release-archive or release-manifest; NAME
//	    defaults to FILE's base name and SIG to FILE.mldsa87.sig. The key is
//	    read from a file (mode 0600 or 0400) or from an environment variable,
//	    never from the command line.
//	releasesign verify -purpose PURPOSE [-name NAME] [-sig SIG] FILE
//	    Verify FILE's signature against the trusted ML-DSA-87 keys built into
//	    internal/update. Fails when that list is empty.
//	releasesign check-key (-key-file FILE | -key-env NAME)
//	    Check that the private key's public key is in the built-in list.
//	releasesign trusted-keys [-require]
//	    Print the built-in list; -require fails when it is empty.
//
// Private key file format (text): the line
// "cenvero-fleet-mldsa87-private-key v1", then "key-id: <id>" and
// "seed: <base64 of the 32-byte FIPS 204 seed>". An environment variable may
// hold that text or its base64 encoding.
package main

import (
	"crypto/mldsa"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/cenvero/fleet/internal/update"
)

const privateKeyMagic = "cenvero-fleet-mldsa87-private-key v1"

// extraTrustedMLDSA87 is empty in every real build. Tests of the release
// scripts set it with -ldflags "-X main.extraTrustedMLDSA87=<base64 public
// key>[,...]" to trust a throwaway key; the release workflow builds this tool
// with a plain `go build`.
var extraTrustedMLDSA87 string

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, os.Getenv, trustedKeys()))
}

// trustedKeys is the built-in ML-DSA-87 list (plus test-only extras).
func trustedKeys() []update.TrustedKey {
	keys := update.TrustedMLDSA87Keys()
	for _, encoded := range strings.Split(extraTrustedMLDSA87, ",") {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if err != nil || len(raw) == 0 {
			continue
		}
		keys = append(keys, update.TrustedKey{
			ID: update.MLDSA87KeyID(raw), Algorithm: update.AlgorithmMLDSA87,
			Status: update.KeyStatusCurrent, PublicKey: base64.StdEncoding.EncodeToString(raw),
		})
	}
	return keys
}

func run(args []string, stdout, stderr io.Writer, getenv func(string) string, trusted []update.TrustedKey) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: releasesign keygen|sign|verify|check-key|trusted-keys [flags]")
		return 2
	}
	var err error
	switch args[0] {
	case "keygen":
		err = keygen(args[1:], stdout)
	case "sign":
		err = sign(args[1:], stdout, getenv, trusted)
	case "verify":
		err = verify(args[1:], stdout, trusted)
	case "check-key":
		err = checkKey(args[1:], stdout, getenv, trusted)
	case "trusted-keys":
		err = listTrusted(args[1:], stdout, trusted)
	default:
		err = usageError(fmt.Sprintf("unknown command %q", args[0]))
	}
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "releasesign %s: %v\n", args[0], err)
	var usage usageError
	if errors.As(err, &usage) {
		return 2
	}
	return 1
}

type usageError string

func (e usageError) Error() string { return string(e) }

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func parseFlags(fs *flag.FlagSet, args []string, positional int) error {
	if err := fs.Parse(args); err != nil {
		return usageError(err.Error())
	}
	if fs.NArg() != positional {
		return usageError(fmt.Sprintf("expected %d argument(s), got %d", positional, fs.NArg()))
	}
	return nil
}

func keygen(args []string, stdout io.Writer) error {
	fs := newFlags("keygen")
	out := fs.String("out", "", "private key file to create (mode 0600)")
	status := fs.String("status", string(update.KeyStatusCurrent), "status for the printed line: current or next-reserved")
	if err := parseFlags(fs, args, 0); err != nil {
		return err
	}
	if *out == "" {
		return usageError("-out is required")
	}
	statusConst := map[string]string{
		string(update.KeyStatusCurrent): "KeyStatusCurrent",
		string(update.KeyStatusNext):    "KeyStatusNext",
	}[*status]
	if statusConst == "" {
		return usageError("-status must be current or next-reserved")
	}
	key, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		return err
	}
	public := key.PublicKey().Bytes()
	id := update.MLDSA87KeyID(public)
	if err := writeNewPrivateKey(*out, encodePrivateKey(id, key.Bytes())); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Wrote the ML-DSA-87 private key %s to %s (mode 0600). Never commit it.\n", id, *out)
	fmt.Fprintf(stdout, "Store its content as the RELEASE_MLDSA87_SECRET_KEY secret of the \"release\" environment.\n")
	fmt.Fprintf(stdout, "Paste this line into trustedMLDSA87Keys in internal/update/signing_key.go:\n\n")
	fmt.Fprintf(stdout, "\t{ID: %q, Algorithm: AlgorithmMLDSA87, Status: %s, PublicKey: %q},\n", id, statusConst, base64.StdEncoding.EncodeToString(public))
	return nil
}

func encodePrivateKey(id string, seed []byte) []byte {
	return []byte(privateKeyMagic + "\nkey-id: " + id + "\nseed: " + base64.StdEncoding.EncodeToString(seed) + "\n")
}

// writeNewPrivateKey creates path exclusively with mode 0600.
func writeNewPrivateKey(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- operator-chosen output path, created exclusively
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; refusing to overwrite a key", path)
		}
		return err
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// parsePrivateKey reads the private key format (or its base64 encoding) and
// checks the recorded key id against the key.
func parsePrivateKey(data []byte) (*mldsa.PrivateKey, error) {
	text := strings.TrimSpace(string(data))
	if !strings.HasPrefix(text, privateKeyMagic) {
		decoded, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(text), ""))
		if err != nil {
			return nil, fmt.Errorf("not an ML-DSA-87 private key (%q) or its base64 encoding", privateKeyMagic)
		}
		text = strings.TrimSpace(string(decoded))
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) != 3 || lines[0] != privateKeyMagic {
		return nil, fmt.Errorf("not an ML-DSA-87 private key file")
	}
	id, ok := strings.CutPrefix(lines[1], "key-id: ")
	if !ok {
		return nil, fmt.Errorf("private key has no key-id line")
	}
	encodedSeed, ok := strings.CutPrefix(lines[2], "seed: ")
	if !ok {
		return nil, fmt.Errorf("private key has no seed line")
	}
	seed, err := base64.StdEncoding.DecodeString(encodedSeed)
	if err != nil || len(seed) != mldsa.PrivateKeySize {
		return nil, fmt.Errorf("private key seed is not %d bytes of base64", mldsa.PrivateKeySize)
	}
	key, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), seed)
	if err != nil {
		return nil, err
	}
	if update.MLDSA87KeyID(key.PublicKey().Bytes()) != id {
		return nil, fmt.Errorf("private key id %s does not match the key", id)
	}
	return key, nil
}

// loadPrivateKey reads the key from -key-file or -key-env.
func loadPrivateKey(keyFile, keyEnv string, getenv func(string) string) (*mldsa.PrivateKey, error) {
	switch {
	case keyFile != "" && keyEnv != "":
		return nil, usageError("use either -key-file or -key-env")
	case keyFile != "":
		info, err := os.Stat(keyFile)
		if err != nil {
			return nil, err
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("refusing private key %s with mode %04o; require 0600 or 0400", keyFile, info.Mode().Perm())
		}
		data, err := os.ReadFile(keyFile) // #nosec G304 -- operator-chosen key file, mode checked above
		if err != nil {
			return nil, err
		}
		return parsePrivateKey(data)
	case keyEnv != "":
		value := getenv(keyEnv)
		if strings.TrimSpace(value) == "" {
			return nil, fmt.Errorf("environment variable %s is empty", keyEnv)
		}
		return parsePrivateKey([]byte(value))
	default:
		return nil, usageError("-key-file or -key-env is required")
	}
}

// The desktop apps are always a zip, and only for these systems.
var appArchiveNamePattern = regexp.MustCompile(`^fleet-app_(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?_(darwin_universal|windows_amd64|windows_arm64)\.zip$`)

var archiveNamePattern = regexp.MustCompile(`^(fleet|fleet-agent)_(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?_(linux|darwin|windows)_(amd64|arm64|armv7)\.(tar\.gz|zip)$`)

// checkSignedName refuses a name that is not the canonical name for purpose.
func checkSignedName(purpose, name string) error {
	switch purpose {
	case update.PurposeReleaseArchive:
		m := archiveNamePattern.FindStringSubmatch(name)
		if !appArchiveNamePattern.MatchString(name) && (m == nil || (m[6] == "windows") != (m[8] == "zip")) {
			return fmt.Errorf("%q is not a release archive name (<fleet|fleet-agent>_<version>_<os>_<arch>.<tar.gz|zip> or fleet-app_<version>_<darwin_universal|windows_amd64|windows_arm64>.zip)", name)
		}
	case update.PurposeReleaseManifest:
		if name != update.ManifestSignedName {
			return fmt.Errorf("the manifest is signed as %q, not %q", update.ManifestSignedName, name)
		}
	default:
		return usageError(fmt.Sprintf("-purpose must be %s or %s", update.PurposeReleaseArchive, update.PurposeReleaseManifest))
	}
	return nil
}

func sign(args []string, stdout io.Writer, getenv func(string) string, trusted []update.TrustedKey) error {
	fs := newFlags("sign")
	keyFile := fs.String("key-file", "", "private key file")
	keyEnv := fs.String("key-env", "", "environment variable holding the private key")
	purpose := fs.String("purpose", "", "release-archive or release-manifest")
	name := fs.String("name", "", "signed name (default: the file's base name)")
	out := fs.String("out", "", "signature file (default: FILE"+update.PQSignatureSuffix+")")
	if err := parseFlags(fs, args, 1); err != nil {
		return err
	}
	file := fs.Arg(0)
	if *name == "" {
		*name = filepath.Base(file)
	}
	if *out == "" {
		*out = file + update.PQSignatureSuffix
	}
	if err := checkSignedName(*purpose, *name); err != nil {
		return err
	}
	key, err := loadPrivateKey(*keyFile, *keyEnv, getenv)
	if err != nil {
		return err
	}
	content, err := os.ReadFile(file) // #nosec G304 -- operator-chosen file to sign
	if err != nil {
		return err
	}
	signature, err := update.SignPQ(key, *purpose, *name, content)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, signature, 0o644); err != nil { // #nosec G306,G703 -- an operator-chosen path; signatures are public release assets
		return err
	}
	id := update.MLDSA87KeyID(key.PublicKey().Bytes())
	if !isTrusted(id, trusted) {
		fmt.Fprintf(stdout, "warning: key %s is not in the built-in trusted list; clients will not accept this signature\n", id)
	}
	fmt.Fprintf(stdout, "signed %s as %s %q with key %s -> %s\n", file, *purpose, *name, id, *out)
	return nil
}

func isTrusted(id string, trusted []update.TrustedKey) bool {
	for _, key := range trusted {
		if key.ID == id {
			return true
		}
	}
	return false
}

func verify(args []string, stdout io.Writer, trusted []update.TrustedKey) error {
	fs := newFlags("verify")
	purpose := fs.String("purpose", "", "release-archive or release-manifest")
	name := fs.String("name", "", "expected signed name (default: the file's base name)")
	sigPath := fs.String("sig", "", "signature file (default: FILE"+update.PQSignatureSuffix+")")
	if err := parseFlags(fs, args, 1); err != nil {
		return err
	}
	file := fs.Arg(0)
	if *name == "" {
		*name = filepath.Base(file)
	}
	if *sigPath == "" {
		*sigPath = file + update.PQSignatureSuffix
	}
	if err := checkSignedName(*purpose, *name); err != nil {
		return err
	}
	if len(trusted) == 0 {
		return fmt.Errorf("no ML-DSA-87 public key is built in (trustedMLDSA87Keys in internal/update/signing_key.go is empty)")
	}
	content, err := os.ReadFile(file) // #nosec G304 -- operator-chosen file to verify
	if err != nil {
		return err
	}
	signature, err := os.ReadFile(*sigPath) // #nosec G304 -- operator-chosen signature file
	if err != nil {
		return err
	}
	if err := update.VerifyPQ(trusted, *purpose, *name, content, signature); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "ML-DSA-87 signature of %s (%s %q) verified\n", file, *purpose, *name)
	return nil
}

func checkKey(args []string, stdout io.Writer, getenv func(string) string, trusted []update.TrustedKey) error {
	fs := newFlags("check-key")
	keyFile := fs.String("key-file", "", "private key file")
	keyEnv := fs.String("key-env", "", "environment variable holding the private key")
	if err := parseFlags(fs, args, 0); err != nil {
		return err
	}
	if len(trusted) == 0 {
		return fmt.Errorf("no ML-DSA-87 public key is built in (trustedMLDSA87Keys in internal/update/signing_key.go is empty); generate one with `releasesign keygen` and embed it before releasing")
	}
	for _, entry := range trusted {
		if _, err := update.ParseTrustedMLDSA87Key(entry); err != nil {
			return err
		}
	}
	key, err := loadPrivateKey(*keyFile, *keyEnv, getenv)
	if err != nil {
		return err
	}
	id := update.MLDSA87KeyID(key.PublicKey().Bytes())
	if !isTrusted(id, trusted) {
		return fmt.Errorf("the private key (id %s) is not in the built-in trusted list; clients would reject its signatures", id)
	}
	fmt.Fprintf(stdout, "ML-DSA-87 private key %s matches a built-in trusted key\n", id)
	return nil
}

func listTrusted(args []string, stdout io.Writer, trusted []update.TrustedKey) error {
	fs := newFlags("trusted-keys")
	require := fs.Bool("require", false, "fail when no key is built in")
	if err := parseFlags(fs, args, 0); err != nil {
		return err
	}
	for _, entry := range trusted {
		if _, err := update.ParseTrustedMLDSA87Key(entry); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s %s %s\n", entry.ID, entry.Algorithm, entry.Status)
	}
	if len(trusted) == 0 {
		if *require {
			return fmt.Errorf("no ML-DSA-87 public key is built in (trustedMLDSA87Keys in internal/update/signing_key.go is empty)")
		}
		fmt.Fprintln(stdout, "no ML-DSA-87 public key is built in")
	}
	return nil
}
