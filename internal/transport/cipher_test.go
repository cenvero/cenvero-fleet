// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"slices"
	"testing"

	fleetcrypto "github.com/cenvero/fleet/internal/crypto"
)

// The cipher list is ordered for speed but pinned for security. Ordering is
// allowed to vary with the CPU; membership is not. If this test fails, someone
// has widened (or narrowed) what a fleet peer will negotiate — which is the
// thing the pin exists to prevent — rather than merely reordered it.
func TestSupportedCiphersSetIsPinned(t *testing.T) {
	want := []string{
		"aes256-gcm@openssh.com",
		"chacha20-poly1305@openssh.com",
	}
	got := slices.Clone(SupportedCiphers())
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("negotiable cipher set changed:\n got %v\nwant %v", got, want)
	}
}

// The other negotiated lists are pinned too. The key-exchange list is checked
// in postquantum_test.go.
func TestNegotiatedAlgorithmListsArePinned(t *testing.T) {
	hostKeys := []string{"ssh-ed25519", "rsa-sha2-512", "rsa-sha2-256"}
	if fleetcrypto.PostQuantumSignaturesAvailable() {
		hostKeys = append(hostKeys, "ssh-mldsa44-ed25519")
	}
	for name, c := range map[string]struct{ got, want []string }{
		"MACs": {SupportedMACs(), []string{
			"hmac-sha2-256-etm@openssh.com", "hmac-sha2-512-etm@openssh.com", "hmac-sha2-256", "hmac-sha2-512",
		}},
		"host key algorithms": {SupportedHostKeyAlgos(), hostKeys},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s changed:\n got %v\nwant %v", name, c.got, c.want)
		}
	}
	// This one follows x/crypto, so an upgrade may add to it: check that no key
	// type in use drops out and that nothing SHA-1 gets in.
	auth := SupportedUserAuthAlgos()
	need := []string{"ssh-ed25519", "rsa-sha2-256", "rsa-sha2-512", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521"}
	if fleetcrypto.PostQuantumSignaturesAvailable() {
		need = append(need, "ssh-mldsa44-ed25519")
	}
	for _, algo := range need {
		if !slices.Contains(auth, algo) {
			t.Errorf("user authentication no longer accepts %s: %v", algo, auth)
		}
	}
	for _, algo := range []string{"ssh-rsa", "ssh-dss"} {
		if slices.Contains(auth, algo) {
			t.Errorf("user authentication accepts %s, which signs with SHA-1", algo)
		}
	}
}

// FND-0095: AES-GCM is preferred only where Go runs it on the CPU's AES
// instructions. A 32-bit build never does, whatever the CPU reports.
func TestAESGCMAcceleratedFollowsTheBuild(t *testing.T) {
	all := cpuAES{x86: true, arm64: true, s390x: true}
	for _, c := range []struct {
		goarch string
		cpu    cpuAES
		want   bool
	}{
		{"amd64", all, true},
		{"amd64", cpuAES{arm64: true, s390x: true}, false},
		{"arm64", all, true},
		{"arm64", cpuAES{x86: true, s390x: true}, false},
		{"s390x", all, true},
		{"s390x", cpuAES{x86: true, arm64: true}, false},
		{"386", all, false},
		{"arm", all, false},
		{"riscv64", all, false},
	} {
		if got := aesGCMAccelerated(c.goarch, c.cpu); got != c.want {
			t.Errorf("aesGCMAccelerated(%s, %+v) = %v, want %v", c.goarch, c.cpu, got, c.want)
		}
	}
	want := "chacha20-poly1305@openssh.com"
	if hasHardwareAES() {
		want = "aes256-gcm@openssh.com"
	}
	if got := SupportedCiphers()[0]; got != want {
		t.Errorf("this machine prefers %s, want %s", got, want)
	}
}

// FND-0095, FND-0659: the client's order wins the negotiation, so a server
// without AES hardware must not offer AES at all; the client cannot know.
func TestServerWithoutAESHardwareOffersOnlyChaCha20(t *testing.T) {
	const aes, chacha = "aes256-gcm@openssh.com", "chacha20-poly1305@openssh.com"
	both := []string{aes, chacha}
	if got := serverCiphers(false, both); !slices.Equal(got, []string{chacha}) {
		t.Errorf("no AES hardware: offers %v, want only %s", got, chacha)
	}
	if got := serverCiphers(true, both); !slices.Equal(got, both) {
		t.Errorf("AES hardware: offers %v, want %v", got, both)
	}
	// A FIPS 140 build has no ChaCha20; AES is then the only choice left.
	if got := serverCiphers(false, []string{aes}); !slices.Contains(got, aes) {
		t.Errorf("no ChaCha20 in this build: offers %v, want AES", got)
	}
	for _, offered := range ServerCiphers() {
		if !slices.Contains(SupportedCiphers(), offered) {
			t.Errorf("servers offer %s, which clients do not", offered)
		}
	}
}
