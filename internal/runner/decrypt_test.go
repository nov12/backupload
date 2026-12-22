package runner

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"filippo.io/age"
)

func testPlaintext(size int) []byte {
	plain := make([]byte, size)
	for i := range plain {
		plain[i] = byte(i*13 + size)
	}
	return plain
}

func decryptBytes(t *testing.T, data []byte, keys DecryptKeys) ([]byte, error) {
	t.Helper()
	method := EncryptionMethodOf(data[:min(len(data), EncryptionHeaderSize)])
	var out bytes.Buffer
	err := Decrypt(context.Background(), bytes.NewReader(data), &out, method, keys)
	return out.Bytes(), err
}

func TestDecryptOpenSSLRoundTrip(t *testing.T) {
	t.Parallel()
	const password = "correct horse battery staple"
	dir := t.TempDir()
	// Sizes around the block and chunk boundaries, where the held-back last block matters.
	// Every size costs two PBKDF2 runs (200k iterations), so only the edges.
	for _, size := range []int{0, 17, opensslChunkSize, opensslChunkSize + 16, 2*opensslChunkSize + 5} {
		plain := testPlaintext(size)
		src, enc := filepath.Join(dir, "plain"), filepath.Join(dir, "enc")
		if err := os.WriteFile(src, plain, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := encryptFileWithOpenSSL(context.Background(), src, enc, password); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(enc)
		if got := EncryptionMethodOf(data[:EncryptionHeaderSize]); got != MethodOpenSSL {
			t.Fatalf("size %d: detected %q", size, got)
		}
		got, err := decryptBytes(t, data, DecryptKeys{Password: password})
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("size %d: round trip failed: %v", size, err)
		}
		if size != 17 {
			continue
		}
		if _, err := decryptBytes(t, data, DecryptKeys{Password: "wrong password"}); !errors.Is(err, ErrWrongKey) {
			// A wrong password yields valid-looking padding about once in 256 tries;
			// this fixed input is known not to.
			t.Fatalf("size %d: wrong password must fail with ErrWrongKey, got %v", size, err)
		}
	}
}

// Files written by the openssl command line tool (as documented for restores
// without backupload) must decrypt too.
func TestDecryptReadsOpenSSLCommandOutput(t *testing.T) {
	t.Parallel()
	opensslBin, err := exec.LookPath("openssl")
	if err != nil {
		t.Skip("openssl CLI not found")
	}
	dir := t.TempDir()
	plain := testPlaintext(100_000)
	src, enc := filepath.Join(dir, "plain"), filepath.Join(dir, "enc")
	if err := os.WriteFile(src, plain, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(opensslBin, "enc", "-aes-256-cbc", "-salt", "-pbkdf2", "-iter", "200000", "-md", "sha256",
		"-pass", "pass:secret", "-in", src, "-out", enc)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("openssl: %v %s", err, out)
	}
	data, _ := os.ReadFile(enc)
	if got, err := decryptBytes(t, data, DecryptKeys{Password: "secret"}); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("decrypting openssl output: %v", err)
	}
}

func TestDecryptAgeWithPasswordAndIdentity(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	plain := testPlaintext(70_000)
	src := filepath.Join(dir, "plain")
	if err := os.WriteFile(src, plain, 0o600); err != nil {
		t.Fatal(err)
	}

	// password mode (no age_recipient)
	enc := filepath.Join(dir, "pw.age")
	if err := encryptFileWithAge(context.Background(), src, enc, "", "pass phrase"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(enc)
	if got := EncryptionMethodOf(data[:EncryptionHeaderSize]); got != MethodAge {
		t.Fatalf("detected %q", got)
	}
	if got, err := decryptBytes(t, data, DecryptKeys{Password: "pass phrase"}); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("age password round trip: %v", err)
	}
	if _, err := decryptBytes(t, data, DecryptKeys{Password: "nope"}); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("wrong age password: %v", err)
	}

	// recipient mode, decrypted with the identity file from age-keygen
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "key.txt")
	if err := os.WriteFile(keyFile, []byte("# created: now\n"+identity.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	enc = filepath.Join(dir, "key.age")
	if err := encryptFileWithAge(context.Background(), src, enc, identity.Recipient().String(), ""); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(enc)
	if got, err := decryptBytes(t, data, DecryptKeys{IdentityFile: keyFile}); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("age identity round trip: %v", err)
	}
	other, _ := age.GenerateX25519Identity()
	otherFile := filepath.Join(dir, "other.txt")
	_ = os.WriteFile(otherFile, []byte(other.String()+"\n"), 0o600)
	if _, err := decryptBytes(t, data, DecryptKeys{IdentityFile: otherFile}); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("wrong identity: %v", err)
	}
	if _, err := decryptBytes(t, data, DecryptKeys{}); err == nil {
		t.Fatal("age without any key must fail")
	}
}

func TestEncryptionMethodOfPlainArchives(t *testing.T) {
	t.Parallel()
	for _, header := range [][]byte{{0x1f, 0x8b, 8, 0}, []byte("PK\x03\x04"), []byte("Salted__"), nil} {
		if got := EncryptionMethodOf(header); got != "" {
			t.Fatalf("%q detected as %q", header, got)
		}
	}
}

func TestDecryptOpenSSLDamagedFiles(t *testing.T) {
	t.Parallel()
	var enc bytes.Buffer
	if err := encryptOpenSSLStream(bytes.NewReader(testPlaintext(100)), &enc, "pw", []byte("saltsalt")); err != nil {
		t.Fatal(err)
	}
	data := enc.Bytes()
	// Without the final block the padding is gone; with this fixed input the
	// new last block does not happen to look padded (1 in 256 would).
	for name, damaged := range map[string][]byte{
		"header only":           data[:16],
		"truncated mid-block":   data[:len(data)-5],
		"truncated whole block": data[:len(data)-16],
	} {
		if _, err := decryptBytes(t, damaged, DecryptKeys{Password: "pw"}); !errors.Is(err, ErrWrongKey) {
			t.Errorf("%s: want ErrWrongKey, got %v", name, err)
		}
	}
}
