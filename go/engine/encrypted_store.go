package engine

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"tailscale.com/ipn"
)

var encryptedStateMagic = []byte("TSOHOS1\x00")

// EncryptedFileStore implements tailscale.com/ipn.StateStore using AES-256-GCM
// with a fresh 96-bit random nonce per write and atomic temp-file replacement.
// The 32-byte key is typically derived inside HarmonyOS HUKS hardware keystore
// so persisted tailscaled.state files are unreadable if copied or backed up.
type EncryptedFileStore struct {
	path string

	mu    sync.Mutex
	key   []byte
	cache map[ipn.StateKey][]byte
}

// NewEncryptedFileStore opens or initializes an AES-256-GCM encrypted state store
// at filePath using the provided 32-byte key.
func NewEncryptedFileStore(filePath string, key []byte) (*EncryptedFileStore, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("state encryption key must be 32 bytes (AES-256), got %d", len(key))
	}
	if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
		return nil, fmt.Errorf("create encrypted store dir: %w", err)
	}
	keyCopy := append([]byte(nil), key...)
	s := &EncryptedFileStore{
		path:  filePath,
		key:   keyCopy,
		cache: make(map[ipn.StateKey][]byte),
	}
	if err := s.loadLocked(); err != nil {
		s.ZeroKey()
		return nil, err
	}
	return s, nil
}

// ZeroKey wipes the in-memory AES key bytes.
func (s *EncryptedFileStore) ZeroKey() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.key {
		s.key[i] = 0
	}
	s.key = nil
}

func (s *EncryptedFileStore) ReadState(id ipn.StateKey) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	val, ok := s.cache[id]
	if !ok {
		return nil, ipn.ErrStateNotExist
	}
	return append([]byte(nil), val...), nil
}

func (s *EncryptedFileStore) WriteState(id ipn.StateKey, bs []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.key) != 32 {
		return errors.New("encrypted state store is closed")
	}
	if bs == nil {
		delete(s.cache, id)
	} else {
		s.cache[id] = append([]byte(nil), bs...)
	}
	return s.persistLocked()
}

func (s *EncryptedFileStore) loadLocked() error {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read state file: %w", err)
	}
	if len(raw) == 0 {
		return nil
	}

	var plaintext []byte
	if bytes.HasPrefix(raw, encryptedStateMagic) {
		payload := raw[len(encryptedStateMagic):]
		block, err := aes.NewCipher(s.key)
		if err != nil {
			return err
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return err
		}
		nonceSize := gcm.NonceSize()
		if len(payload) < nonceSize+gcm.Overhead() {
			return errors.New("corrupted encrypted state file")
		}
		nonce := payload[:nonceSize]
		ciphertext := payload[nonceSize:]
		plaintext, err = gcm.Open(nil, nonce, ciphertext, encryptedStateMagic)
		if err != nil {
			return fmt.Errorf("decrypt state file (wrong HUKS key or tampered file): %w", err)
		}
	} else {
		// Transparent migration from an existing plaintext tailscaled.state JSON file.
		plaintext = raw
	}

	var decoded map[ipn.StateKey][]byte
	if err := json.Unmarshal(plaintext, &decoded); err != nil {
		return fmt.Errorf("decode state JSON: %w", err)
	}
	if decoded == nil {
		decoded = make(map[ipn.StateKey][]byte)
	}
	s.cache = decoded
	return nil
}

func (s *EncryptedFileStore) persistLocked() error {
	plaintext, err := json.Marshal(s.cache)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	sealed := gcm.Seal(nil, nonce, plaintext, encryptedStateMagic)

	out := make([]byte, 0, len(encryptedStateMagic)+len(nonce)+len(sealed))
	out = append(out, encryptedStateMagic...)
	out = append(out, nonce...)
	out = append(out, sealed...)

	tmpPath := s.path + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(out); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, s.path)
}
