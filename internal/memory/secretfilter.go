package memory

import (
	"strings"

	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/secretfilter"
)

// SecretFilterEnabled reports whether write-time secret filtering is on.
// Reading the feature config live lets config changes apply immediately in
// long-lived MCP server sessions.
func SecretFilterEnabled() bool {
	return features.Load().On(features.SecretFilter)
}

func checkNewMemory(nm NewMemory) error {
	if nm.AllowSecret || !SecretFilterEnabled() {
		return nil
	}
	if err := secretfilter.CheckText("title", nm.Title); err != nil {
		return err
	}
	if err := secretfilter.CheckText("body", nm.Body); err != nil {
		return err
	}
	for _, ref := range nm.Refs {
		if ref.Type == RefTag {
			if err := secretfilter.CheckText("tags", ref.Value); err != nil {
				return err
			}
		}
	}
	return secretfilter.CheckExtra(nm.Extra)
}

// CheckRateSecrets validates newly authored reason and replacement fields
// against the write-time secret filter before any transaction begins.
func CheckRateSecrets(in RateInput) error {
	if in.AllowSecret || !SecretFilterEnabled() {
		return nil
	}
	if r := strings.TrimSpace(in.Reason); r != "" {
		if err := secretfilter.CheckText("reason", r); err != nil {
			return err
		}
	}
	if in.Replacement != nil {
		if err := secretfilter.CheckText("title", in.Replacement.Title); err != nil {
			return err
		}
		if err := secretfilter.CheckText("body", in.Replacement.Body); err != nil {
			return err
		}
		for _, ref := range in.Replacement.Refs {
			if ref.Type == RefTag {
				if err := secretfilter.CheckText("tags", ref.Value); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
