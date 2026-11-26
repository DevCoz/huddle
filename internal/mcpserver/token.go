package mcpserver

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LoadOrCreateToken reads the MCP auth token from tokenPath, or generates a new
// 43-character URL-safe random token and writes it with mode 0600 on first run.
func LoadOrCreateToken(tokenPath string) (string, error) {
	if tok, err := readToken(tokenPath); err == nil {
		return tok, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	if err := os.MkdirAll(filepath.Dir(tokenPath), 0o700); err != nil {
		return "", fmt.Errorf("create config dir for token: %w", err)
	}

	tok, err := generateToken()
	if err != nil {
		return "", err
	}

	f, err := os.OpenFile(tokenPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return readToken(tokenPath)
		}
		return "", fmt.Errorf("create token file: %w", err)
	}
	_, werr := f.WriteString(tok + "\n")
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(tokenPath)
		return "", fmt.Errorf("write token file: %w", werr)
	}
	if cerr != nil {
		return "", fmt.Errorf("close token file: %w", cerr)
	}
	_ = os.Chmod(tokenPath, 0o600)
	return tok, nil
}

func readToken(tokenPath string) (string, error) {
	data, err := os.ReadFile(tokenPath)
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(data))
	if tok == "" {
		return "", fmt.Errorf("token file %s is empty", tokenPath)
	}
	return tok, nil
}

func generateToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}
