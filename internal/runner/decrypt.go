package runner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"filippo.io/age"
	"golang.org/x/crypto/pbkdf2"
)

// Encryption methods as named in the config (encryption_method).
const (
	MethodAge     = "age"
	MethodOpenSSL = "openssl"
)

const ageHeaderPrefix = "age-encryption.org/"

// ErrWrongKey reports a password or age identity that does not decrypt the file.
var ErrWrongKey = errors.New("wrong password or key, or the file is damaged")

// EncryptionHeaderSize is how many leading bytes EncryptionMethodOf needs.
const EncryptionHeaderSize = 32

// EncryptionMethodOf tells from the first bytes of a file how backupload
// encrypted it: MethodAge, MethodOpenSSL, or "" when it is neither.
func EncryptionMethodOf(header []byte) string {
	switch {
	case bytes.HasPrefix(header, []byte(ageHeaderPrefix)):
		return MethodAge
	case bytes.HasPrefix(header, []byte(opensslSaltedPrefix)) && len(header) >= len(opensslSaltedPrefix)+8:
		return MethodOpenSSL
	}
	return ""
}

// DecryptKeys holds what Decrypt may use.
type DecryptKeys struct {
	// Password decrypts OpenSSL files and age files encrypted with a
	// password (no age_recipient).
	Password string
	// IdentityFile is an age identity file (from age-keygen), for age files
	// encrypted to an age_recipient.
	IdentityFile string
}

// Decrypt streams the plaintext of an archive that backupload encrypted with
// method into dst. Cancelling ctx stops it. With a wrong key it returns an
// error wrapping ErrWrongKey; dst may then have received data already.
func Decrypt(ctx context.Context, src io.Reader, dst io.Writer, method string, keys DecryptKeys) error {
	src = newProgressReader(ctx, src, nil)
	switch method {
	case MethodOpenSSL:
		if keys.Password == "" {
			return errors.New("OpenSSL-encrypted files need the password")
		}
		return decryptOpenSSLStream(src, dst, keys.Password)
	case MethodAge:
		identities, err := ageIdentities(keys)
		if err != nil {
			return err
		}
		return decryptAgeStream(src, dst, identities)
	default:
		return fmt.Errorf("unsupported encryption method %q", method)
	}
}

func ageIdentities(keys DecryptKeys) ([]age.Identity, error) {
	var identities []age.Identity
	if path := strings.TrimSpace(keys.IdentityFile); path != "" {
		file, err := os.Open(path)
		if err != nil {
			return nil, fmt.Errorf("age identity file: %w", err)
		}
		defer file.Close()
		parsed, err := age.ParseIdentities(file)
		if err != nil {
			return nil, fmt.Errorf("age identity file %s: %w", path, err)
		}
		identities = append(identities, parsed...)
	}
	if keys.Password != "" {
		scrypt, err := age.NewScryptIdentity(keys.Password)
		if err != nil {
			return nil, err
		}
		identities = append(identities, scrypt)
	}
	if len(identities) == 0 {
		return nil, errors.New("age-encrypted files need an identity file (age_recipient) or the password")
	}
	return identities, nil
}

func decryptAgeStream(src io.Reader, dst io.Writer, identities []age.Identity) error {
	plain, err := age.Decrypt(src, identities...)
	if err != nil {
		var noMatch *age.NoIdentityMatchError
		if errors.As(err, &noMatch) {
			return fmt.Errorf("%w: %v", ErrWrongKey, err)
		}
		return err
	}
	if _, err := io.Copy(dst, plain); err != nil {
		return fmt.Errorf("%w: %v", ErrWrongKey, err) // age authenticates every chunk
	}
	return nil
}

// decryptOpenSSLStream reverses encryptOpenSSLStream. The format has no
// authentication: a wrong password is usually noticed by invalid padding at the
// very end, after the rest has been written.
func decryptOpenSSLStream(src io.Reader, dst io.Writer, password string) error {
	reader := bufio.NewReaderSize(src, opensslChunkSize)
	header := make([]byte, len(opensslSaltedPrefix)+8)
	if _, err := io.ReadFull(reader, header); err != nil || EncryptionMethodOf(header) != MethodOpenSSL {
		return errors.New("not an OpenSSL-encrypted file (missing Salted__ header)")
	}
	derived := pbkdf2.Key([]byte(password), header[len(opensslSaltedPrefix):], opensslIter, 48, sha256.New)
	block, err := aes.NewCipher(derived[:32])
	if err != nil {
		return err
	}
	mode := cipher.NewCBCDecrypter(block, derived[32:48])

	// Decrypt chunk by chunk, always holding back the last block: it carries
	// the padding, which is only known to be last at EOF.
	buf := make([]byte, opensslChunkSize+aes.BlockSize)
	held := 0
	for {
		n, err := io.ReadFull(reader, buf[held:])
		total := held + n
		final := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		if err != nil && !final {
			return err
		}
		if final {
			if total == 0 || total%aes.BlockSize != 0 {
				return fmt.Errorf("%w: the encrypted data is not a whole number of blocks", ErrWrongKey)
			}
			mode.CryptBlocks(buf[:total], buf[:total])
			plain, err := pkcs7Unpad(buf[:total], aes.BlockSize)
			if err != nil {
				return err
			}
			_, err = dst.Write(plain)
			return err
		}
		ready := total - aes.BlockSize // a multiple of the block size
		mode.CryptBlocks(buf[:ready], buf[:ready])
		if _, err := dst.Write(buf[:ready]); err != nil {
			return err
		}
		held = copy(buf, buf[ready:total])
	}
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	pad := int(data[len(data)-1])
	if pad < 1 || pad > blockSize || pad > len(data) {
		return nil, fmt.Errorf("%w (invalid padding)", ErrWrongKey)
	}
	for _, b := range data[len(data)-pad:] {
		if int(b) != pad {
			return nil, fmt.Errorf("%w (invalid padding)", ErrWrongKey)
		}
	}
	return data[:len(data)-pad], nil
}
