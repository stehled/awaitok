package catalog

import (
	"awaitok/pkg/webhook"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"fmt"
	"os"
)

// ExecutorAuth is independent of the outbound webhook signing profile.
type ExecutorAuth struct {
	Mode, Profile string
	MLDSA         ExecutorKey      `json:"ml_dsa_44"`
	Ed25519       ExecutorKey      `json:"ed25519"`
	Fingerprint   string           `json:"-"`
	Verifier      webhook.Verifier `json:"-"`
}

type ExecutorKey struct {
	ID   string `json:"key_id"`
	File string `json:"public_key_file"`
}

func (d *Deployment) loadExecutorKeys(root *os.Root) error {
	for id, c := range d.Connections {
		auth := &c.ExecutorAuth
		if auth.Mode != "signature" {
			continue
		}
		if !c.Files.Enabled && c.ResultURL == "" {
			return fmt.Errorf("connection %s: executor signatures require files or results", id)
		}
		if auth.Profile == webhook.Hybrid && auth.MLDSA.ID == auth.Ed25519.ID {
			return fmt.Errorf("connection %s: hybrid executor keys need distinct IDs", id)
		}
		v := webhook.Verifier{Profile: auth.Profile}
		// The pin commits to the configured identities and the actual key material,
		// independent of the locations of the local files.
		hash := sha256.New()
		_, _ = fmt.Fprintf(hash, "awaitok-executor-v1\n%s\n", auth.Profile)
		if auth.Profile != webhook.Ed25519 {
			raw, err := root.ReadFile(auth.MLDSA.File)
			if err != nil {
				return fmt.Errorf("connection %s: cannot read executor ML-DSA-44 key", id)
			}
			pk, err := mldsa.NewPublicKey(mldsa.MLDSA44(), raw)
			if err != nil {
				return fmt.Errorf("connection %s: invalid executor ML-DSA-44 key", id)
			}
			v.Keys = map[string]*mldsa.PublicKey{auth.MLDSA.ID: pk}
			_, _ = fmt.Fprintf(hash, "%s:%x\n", auth.MLDSA.ID, raw)
		}
		if auth.Profile != webhook.MLDSA44 {
			raw, err := root.ReadFile(auth.Ed25519.File)
			if err != nil || len(raw) != ed25519.PublicKeySize {
				return fmt.Errorf("connection %s: invalid executor Ed25519 key", id)
			}
			v.Ed25519Keys = map[string]ed25519.PublicKey{auth.Ed25519.ID: raw}
			_, _ = fmt.Fprintf(hash, "%s:%x\n", auth.Ed25519.ID, raw)
		}
		auth.Verifier = v
		auth.Fingerprint = fmt.Sprintf("%x", hash.Sum(nil))
		d.Connections[id] = c
	}
	return nil
}
