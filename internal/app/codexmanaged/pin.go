package codexmanaged

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

type exactPin struct {
	Binary  string `json:"binary"`
	Version string `json:"version"`
}

func readExactPin(ctx context.Context, root string, ops operations) (string, bool, error) {
	raw, err := os.ReadFile(filepath.Join(root, "exact-version.json"))
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", true, err
	}
	var pin exactPin
	if err = json.Unmarshal(raw, &pin); err != nil {
		return "", true, err
	}
	if !filepath.IsAbs(pin.Binary) || pin.Version == "" {
		return "", true, fmt.Errorf("invalid managed Codex pin")
	}
	verified, err := verifyCandidate(ctx, pin.Binary, ops)
	if err != nil {
		return "", true, err
	}
	if verified.version.text != pin.Version {
		return "", true, fmt.Errorf("pinned Codex version changed")
	}
	return pin.Binary, true, nil
}
