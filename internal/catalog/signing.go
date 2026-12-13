package catalog

import (
	"awaitok/pkg/webhook"
	"crypto/mldsa"
	"fmt"
	"os"
)

// signingProfiles resolves deployment defaults without reading secret files.
func (d *Deployment) signingProfiles() map[string]bool {
	profiles := map[string]bool{}
	if len(d.Connections) == 0 {
		profiles[webhook.MLDSA44] = true
	}
	for id, c := range d.Connections {
		if c.SignatureProfile == "" {
			c.SignatureProfile = webhook.MLDSA44
			d.Connections[id] = c
		}
		profiles[c.SignatureProfile] = true
	}
	return profiles
}

func (d *Deployment) validateSigning() error {
	profiles := d.signingProfiles()
	if d.SigningKeyID == "" {
		d.SigningKeyID = "local"
	}
	if d.Ed25519KeyID == "" {
		d.Ed25519KeyID = "ed25519"
	}
	if (profiles[webhook.MLDSA44] || profiles[webhook.Hybrid]) && d.SigningKeyFile == "" {
		return fmt.Errorf("ml-dsa-44 requires signing_key_file")
	}
	if (profiles[webhook.Ed25519] || profiles[webhook.Hybrid]) && d.Ed25519KeyFile == "" {
		return fmt.Errorf("ed25519 requires ed25519_key_file")
	}
	if profiles[webhook.Hybrid] && d.SigningKeyID == d.Ed25519KeyID {
		return fmt.Errorf("hybrid keys require distinct IDs")
	}
	return nil
}

// LoadSigners runs before opening listeners. Offline catalog validation and
// policy evaluation never need access to the private keys.
func (d *Deployment) LoadSigners() (map[string]webhook.Signer, error) {
	signers := map[string]webhook.Signer{}
	profiles := d.signingProfiles()
	keys := webhook.Signer{MLDSAKeyID: d.SigningKeyID, Ed25519KeyID: d.Ed25519KeyID}
	if profiles[webhook.MLDSA44] || profiles[webhook.Hybrid] {
		seed, err := os.ReadFile(d.SigningKeyFile)
		if err != nil {
			return nil, fmt.Errorf("cannot read ml-dsa-44 signing key")
		}
		keys.MLDSAKey, err = mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
		if err != nil {
			return nil, fmt.Errorf("invalid ml-dsa-44 signing key")
		}
	}
	if profiles[webhook.Ed25519] || profiles[webhook.Hybrid] {
		raw, err := os.ReadFile(d.Ed25519KeyFile)
		if err != nil {
			return nil, fmt.Errorf("cannot read ed25519 signing key")
		}
		keys.Ed25519Key = raw
	}
	for profile := range profiles {
		keys.Profile = profile
		if err := keys.Validate(); err != nil {
			return nil, fmt.Errorf("%s signing profile: %w", profile, err)
		}
		signers[profile] = keys
	}
	return signers, nil
}
