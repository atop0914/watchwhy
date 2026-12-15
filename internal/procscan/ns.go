package procscan

import "os"

// ReadUIDMap reads the uid_map file at path. Parsing is deliberate in
// internal/env: this layer only fetches the kernel's text, so a fixture can
// supply a mapping without a real user namespace.
func ReadUIDMap(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
