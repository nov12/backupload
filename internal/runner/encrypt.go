package runner

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"filippo.io/age"
	"golang.org/x/crypto/pbkdf2"
)

const (
	opensslSaltedPrefix = "Salted__"
	opensslIter         = 200000
	// opensslChunkSize must be a multiple of aes.BlockSize.
	opensslChunkSize = 1 << 20
)

// encryptFile dispatches to the configured encryption method. Data is streamed:
// memory use does not depend on the file size.
func encryptFile(ctx context.Context, srcPath, dstPath, method, ageRecipient, password string) error {
	switch method {
	case "age":
		return encryptFileWithAge(ctx, srcPath, dstPath, ageRecipient, password)
	case "openssl":
		return encryptFileWithOpenSSL(ctx, srcPath, dstPath, password)
	default:
		return fmt.Errorf("unsupported encryption method %q", method)
	}
}

// encryptFileWithAge encrypts a file using age public recipients or passphrase mode.
func encryptFileWithAge(ctx context.Context, srcPath, dstPath, recipientValue, password string) error {
	recipients, err := parseAgeRecipients(recipientValue)
	if err != nil {
		return err
	}
	if len(recipients) == 0 {
		if strings.TrimSpace(password) == "" {
			return errors.New("age requires age_recipient or password")
		}
		scryptRecipient, err := age.NewScryptRecipient(password)
		if err != nil {
			return err
		}
		recipients = []age.Recipient{scryptRecipient}
	}

	return writeFileWith(dstPath, func(out io.Writer) error {
		w, err := age.Encrypt(out, recipients...)
		if err != nil {
			return err
		}
		if err := copyIntoWriter(ctx, srcPath, w); err != nil {
			_ = w.Close()
			return err
		}
		return w.Close()
	})
}

// parseAgeRecipients parses a single recipient or recipients from file: syntax.
func parseAgeRecipients(value string) ([]age.Recipient, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}

	if strings.HasPrefix(value, "file:") {
		path := strings.TrimSpace(strings.TrimPrefix(value, "file:"))
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}

		lines := strings.Split(string(data), "\n")
		result := make([]age.Recipient, 0, len(lines))
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			recipient, err := age.ParseX25519Recipient(line)
			if err != nil {
				return nil, err
			}
			result = append(result, recipient)
		}
		return result, nil
	}

	recipient, err := age.ParseX25519Recipient(value)
	if err != nil {
		return nil, err
	}
	return []age.Recipient{recipient}, nil
}

// encryptFileWithOpenSSL creates output compatible with
// `openssl enc -d -aes-256-cbc -salt -pbkdf2 -iter 200000 -md sha256 -pass pass:...`.
func encryptFileWithOpenSSL(ctx context.Context, srcPath, dstPath, password string) error {
	if strings.TrimSpace(password) == "" {
		return errors.New("openssl encryption requires password")
	}

	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	salt := make([]byte, 8)
	if _, err := rand.Read(salt); err != nil {
		return err
	}

	return writeFileWith(dstPath, func(out io.Writer) error {
		return encryptOpenSSLStream(newProgressReader(ctx, src, nil), out, password, salt)
	})
}

// encryptOpenSSLStream writes "Salted__" + salt + AES-256-CBC(PKCS#7) of src.
func encryptOpenSSLStream(src io.Reader, dst io.Writer, password string, salt []byte) error {
	derived := pbkdf2.Key([]byte(password), salt, opensslIter, 48, sha256.New)
	block, err := aes.NewCipher(derived[:32])
	if err != nil {
		return err
	}
	mode := cipher.NewCBCEncrypter(block, derived[32:48])

	if _, err := dst.Write([]byte(opensslSaltedPrefix)); err != nil {
		return err
	}
	if _, err := dst.Write(salt); err != nil {
		return err
	}

	buf := make([]byte, opensslChunkSize)
	for {
		n, err := io.ReadFull(src, buf)
		switch {
		case err == nil:
			// Full chunk; more data may follow, so no padding yet.
			mode.CryptBlocks(buf, buf)
			if _, err := dst.Write(buf); err != nil {
				return err
			}
		case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
			// Final (possibly empty) chunk: PKCS#7 always adds 1..16 bytes.
			final := pkcs7Pad(buf[:n], aes.BlockSize)
			mode.CryptBlocks(final, final)
			_, err := dst.Write(final)
			return err
		default:
			return err
		}
	}
}

// pkcs7Pad pads plaintext bytes to fit AES block size.
func pkcs7Pad(src []byte, blockSize int) []byte {
	pad := blockSize - (len(src) % blockSize)
	result := make([]byte, len(src)+pad)
	copy(result, src)
	for i := len(src); i < len(result); i++ {
		result[i] = byte(pad)
	}
	return result
}

// writeFileWith creates dstPath (0600) and writes it through a buffered writer.
// On error the partial file is removed.
func writeFileWith(dstPath string, write func(io.Writer) error) error {
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	buffered := bufio.NewWriterSize(out, 1<<20)
	if err := write(buffered); err != nil {
		_ = out.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if err := buffered.Flush(); err != nil {
		_ = out.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dstPath)
		return err
	}
	return nil
}

// fileSHA256 returns a lowercase SHA256 hex digest for a file.
func fileSHA256(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, newProgressReader(ctx, f, nil)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
