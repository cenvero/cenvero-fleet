// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package update

import (
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// Post-quantum release signatures.
//
// Every file the updater verifies (release archives and the manifest) carries
// two detached signatures: the minisign (Ed25519) one old clients already
// check, and an ML-DSA-87 (FIPS 204) one in <file>.mldsa87.sig. A client that
// embeds at least one ML-DSA-87 key requires both (hybrid: an attacker must
// break both schemes); old clients never fetch the new files.
//
// Signature file format, version 1 (UTF-8 text, LF line endings, exactly these
// six lines in this order, at most maxPQSignatureFileSize bytes):
//
//	cenvero-fleet-mldsa87-signature v1
//	key-id: <16 lowercase hex digits, see MLDSA87KeyID>
//	purpose: <release-archive | release-manifest>
//	name: <the file's canonical name, e.g. fleet_1.2.3_linux_amd64.tar.gz or manifest.json>
//	sha256: <64 lowercase hex digits of the file's SHA-256>
//	signature: <standard base64 of the 4627-byte ML-DSA-87 signature>
//
// The signature is ML-DSA-87 over PQSignedMessage(purpose, name, sha256) with
// the ML-DSA context string PQSignatureContext. purpose and name in the file
// are informative only: the verifier rebuilds the message from the purpose
// and canonical name IT expects and the SHA-256 of the bytes it holds, so a
// signature for one file, product, version, target or purpose never verifies
// as another.
const (
	// AlgorithmMLDSA87 names the post-quantum signature algorithm.
	AlgorithmMLDSA87 = "ML-DSA-87"
	// PQSignatureSuffix is appended to a file's URL or path for its
	// ML-DSA-87 signature.
	PQSignatureSuffix = ".mldsa87.sig"
	// PQSignatureContext is the ML-DSA context string (domain separation).
	PQSignatureContext = "cenvero-fleet release signature v1"
	// PurposeReleaseArchive signs a fleet or fleet-agent release archive.
	PurposeReleaseArchive = "release-archive"
	// PurposeReleaseManifest signs the release manifest.
	PurposeReleaseManifest = "release-manifest"
	// ManifestSignedName is the canonical name signed for the manifest.
	ManifestSignedName = "manifest.json"

	pqSignatureMagic       = "cenvero-fleet-mldsa87-signature v1"
	pqSignedMessageMagic   = "cenvero-fleet signed file v1"
	pqKeyIDDomain          = "cenvero-fleet mldsa87 public key\x00"
	maxPQSignatureFileSize = 16 << 10
)

// KeyStatus says how a trusted key is used.
type KeyStatus string

const (
	// KeyStatusCurrent is the key releases are signed with now.
	KeyStatusCurrent KeyStatus = "current"
	// KeyStatusNext is a reserved next key: trusted now so releases can
	// switch to it without reinstalling clients.
	KeyStatusNext KeyStatus = "next-reserved"
)

// TrustedKey is one entry of a built-in trusted public key list.
type TrustedKey struct {
	// ID is MLDSA87KeyID of the public key.
	ID string
	// Algorithm is AlgorithmMLDSA87.
	Algorithm string
	// Status is KeyStatusCurrent or KeyStatusNext; both verify.
	Status KeyStatus
	// PublicKey is the standard base64 encoding of the 2592-byte public key.
	PublicKey string
}

// MLDSA87KeyID derives a key id from an ML-DSA-87 public key: the first 8
// bytes of SHA-256("cenvero-fleet mldsa87 public key\x00" || key), as 16
// lowercase hex digits.
func MLDSA87KeyID(publicKey []byte) string {
	sum := sha256.Sum256(append([]byte(pqKeyIDDomain), publicKey...))
	return hex.EncodeToString(sum[:8])
}

// PQSignedMessage is the message an ML-DSA-87 release signature signs.
func PQSignedMessage(purpose, name string, sha256Sum []byte) []byte {
	return []byte(pqSignedMessageMagic + "\n" +
		"purpose: " + purpose + "\n" +
		"name: " + name + "\n" +
		"sha256: " + hex.EncodeToString(sha256Sum) + "\n")
}

// parsedTrustedKey is a TrustedKey whose public key has been decoded.
type parsedTrustedKey struct {
	TrustedKey
	key *mldsa.PublicKey
}

// ParseTrustedMLDSA87Key checks a trusted list entry: algorithm, status,
// encoding, size and that its ID is the one derived from the key.
func ParseTrustedMLDSA87Key(entry TrustedKey) (*mldsa.PublicKey, error) {
	if entry.Algorithm != AlgorithmMLDSA87 {
		return nil, fmt.Errorf("trusted key %q: algorithm %q is not %s", entry.ID, entry.Algorithm, AlgorithmMLDSA87)
	}
	if entry.Status != KeyStatusCurrent && entry.Status != KeyStatusNext {
		return nil, fmt.Errorf("trusted key %q: unknown status %q", entry.ID, entry.Status)
	}
	raw, err := base64.StdEncoding.DecodeString(entry.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("trusted key %q: public key is not base64: %w", entry.ID, err)
	}
	if len(raw) != mldsa.MLDSA87PublicKeySize {
		return nil, fmt.Errorf("trusted key %q: public key is %d bytes, want %d", entry.ID, len(raw), mldsa.MLDSA87PublicKeySize)
	}
	if id := MLDSA87KeyID(raw); id != entry.ID {
		return nil, fmt.Errorf("trusted key %q: id does not match its public key (derived %s)", entry.ID, id)
	}
	key, err := mldsa.NewPublicKey(mldsa.MLDSA87(), raw)
	if err != nil {
		return nil, fmt.Errorf("trusted key %q: %w", entry.ID, err)
	}
	return key, nil
}

func parseTrustedMLDSA87Keys(entries []TrustedKey) ([]parsedTrustedKey, error) {
	parsed := make([]parsedTrustedKey, 0, len(entries))
	for _, entry := range entries {
		key, err := ParseTrustedMLDSA87Key(entry)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, parsedTrustedKey{TrustedKey: entry, key: key})
	}
	return parsed, nil
}

// PQSignature is a parsed .mldsa87.sig file.
type PQSignature struct {
	KeyID     string
	Purpose   string
	Name      string
	SHA256    string
	Signature []byte
}

var (
	pqKeyIDPattern  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	pqSHA256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// MarshalText encodes the signature file.
func (s PQSignature) MarshalText() ([]byte, error) {
	if strings.ContainsAny(s.Purpose+s.Name, "\r\n") {
		return nil, fmt.Errorf("purpose and name must be single lines")
	}
	return []byte(pqSignatureMagic + "\n" +
		"key-id: " + s.KeyID + "\n" +
		"purpose: " + s.Purpose + "\n" +
		"name: " + s.Name + "\n" +
		"sha256: " + s.SHA256 + "\n" +
		"signature: " + base64.StdEncoding.EncodeToString(s.Signature) + "\n"), nil
}

// ParsePQSignature parses a signature file strictly (see the format above).
func ParsePQSignature(data []byte) (PQSignature, error) {
	if len(data) > maxPQSignatureFileSize {
		return PQSignature{}, fmt.Errorf("ML-DSA-87 signature file is larger than %d bytes", maxPQSignatureFileSize)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 6 || lines[0] != pqSignatureMagic {
		return PQSignature{}, fmt.Errorf("not a %q file", pqSignatureMagic)
	}
	fields := make([]string, 5)
	for i, label := range []string{"key-id", "purpose", "name", "sha256", "signature"} {
		value, ok := strings.CutPrefix(lines[i+1], label+": ")
		if !ok {
			return PQSignature{}, fmt.Errorf("ML-DSA-87 signature line %d is not %q", i+2, label)
		}
		fields[i] = value
	}
	sig := PQSignature{KeyID: fields[0], Purpose: fields[1], Name: fields[2], SHA256: fields[3]}
	if !pqKeyIDPattern.MatchString(sig.KeyID) || !pqSHA256Pattern.MatchString(sig.SHA256) {
		return PQSignature{}, fmt.Errorf("ML-DSA-87 signature has a malformed key id or sha256")
	}
	raw, err := base64.StdEncoding.DecodeString(fields[4])
	if err != nil || len(raw) != mldsa.MLDSA87SignatureSize {
		return PQSignature{}, fmt.Errorf("ML-DSA-87 signature is not %d bytes of base64", mldsa.MLDSA87SignatureSize)
	}
	sig.Signature = raw
	return sig, nil
}

// SignPQ signs content as the file name with purpose and returns the
// signature file. The release signing tool uses it; clients never sign.
func SignPQ(privateKey *mldsa.PrivateKey, purpose, name string, content []byte) ([]byte, error) {
	if privateKey == nil || privateKey.PublicKey().Parameters() != mldsa.MLDSA87() {
		return nil, fmt.Errorf("an ML-DSA-87 private key is required")
	}
	sum := sha256.Sum256(content)
	signature, err := privateKey.Sign(nil, PQSignedMessage(purpose, name, sum[:]), &mldsa.Options{Context: PQSignatureContext})
	if err != nil {
		return nil, err
	}
	return PQSignature{
		KeyID:     MLDSA87KeyID(privateKey.PublicKey().Bytes()),
		Purpose:   purpose,
		Name:      name,
		SHA256:    hex.EncodeToString(sum[:]),
		Signature: signature,
	}.MarshalText()
}

// VerifyPQ verifies an ML-DSA-87 signature file over content, which the caller
// expects to be the file name with purpose, against the trusted keys (current
// or next). It fails when no key is trusted.
func VerifyPQ(trusted []TrustedKey, purpose, name string, content, signatureFile []byte) error {
	return VerifyPQDigest(trusted, purpose, name, sha256.Sum256(content), signatureFile)
}

// VerifyPQDigest is VerifyPQ for a file known only by its SHA-256.
func VerifyPQDigest(trusted []TrustedKey, purpose, name string, sum [sha256.Size]byte, signatureFile []byte) error {
	keys, err := parseTrustedMLDSA87Keys(trusted)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return fmt.Errorf("no ML-DSA-87 public key is trusted")
	}
	sig, err := ParsePQSignature(signatureFile)
	if err != nil {
		return err
	}
	if sig.Purpose != purpose || sig.Name != name {
		return fmt.Errorf("ML-DSA-87 signature is for %s %q, not %s %q", sig.Purpose, sig.Name, purpose, name)
	}
	if sig.SHA256 != hex.EncodeToString(sum[:]) {
		return fmt.Errorf("ML-DSA-87 signature does not match the content of %s (SHA-256 differs)", name)
	}
	message := PQSignedMessage(purpose, name, sum[:])
	for _, key := range keys {
		if key.ID != sig.KeyID {
			continue
		}
		if err := mldsa.Verify(key.key, message, sig.Signature, &mldsa.Options{Context: PQSignatureContext}); err != nil {
			return fmt.Errorf("ML-DSA-87 signature verification failed for %s", name)
		}
		return nil
	}
	return fmt.Errorf("ML-DSA-87 signature of %s is by key %s, which is not trusted", name, sig.KeyID)
}

// releaseArchiveName is the canonical release archive name of role at
// version for target (goos-arch), as GoReleaser names it.
func releaseArchiveName(role artifactRole, version, target string) (string, error) {
	goos, arch, ok := strings.Cut(target, "-")
	if !ok || !knownUpdateOS[goos] || !knownUpdateArch[arch] {
		return "", fmt.Errorf("invalid release target %q", target)
	}
	canonical, err := canonicalSemVersion(version)
	if err != nil {
		return "", err
	}
	ext := "tar.gz"
	if goos == "windows" || role == artifactRoleFleetApp {
		ext = "zip"
	}
	return fmt.Sprintf("%s_%s_%s_%s.%s", role, strings.TrimPrefix(canonical, "v"), goos, arch, ext), nil
}
