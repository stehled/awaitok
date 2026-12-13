package main

import (
	"awaitok/pkg/webhook"
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"errors"
	"os"
)

// ML-DSA-44 uses a raw seed. Ed25519 uses seed || public key, so
// switching algorithms cannot silently reinterpret a 32-byte seed.
func generateKeys(alg, private, public string) error {
	if alg == webhook.Ed25519 {
		pk, sk, err := ed25519.GenerateKey(nil)
		if err != nil {
			return err
		}
		return writeKeys(private, public, sk, pk)
	}
	sk, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		return err
	}
	return writeKeys(private, public, sk.Bytes(), sk.PublicKey().Bytes())
}

func writeKeys(private, public string, secretBytes, publicBytes []byte) error {
	secret, err := os.OpenFile(private, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	pub, err := os.OpenFile(public, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		secret.Close()
		os.Remove(private)
		return err
	}
	_, writeSecret := secret.Write(secretBytes)
	_, writePublic := pub.Write(publicBytes)
	return errors.Join(writeSecret, writePublic, secret.Close(), pub.Close())
}

func exportPublic(alg, path string) error {
	seed, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if alg == webhook.Ed25519 {
		sk := ed25519.PrivateKey(seed)
		if len(sk) != ed25519.PrivateKeySize || !bytes.Equal(sk, ed25519.NewKeyFromSeed(sk.Seed())) {
			return errors.New("invalid Ed25519 private key")
		}
		_, err = os.Stdout.Write(sk.Public().(ed25519.PublicKey))
		return err
	}
	sk, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(sk.PublicKey().Bytes())
	return err
}
