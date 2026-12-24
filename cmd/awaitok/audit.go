package main

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

type auditEvent struct {
	ID       int64  `json:"id"`
	Action   string `json:"action_id"`
	Revision int64  `json:"revision"`
	At       int64  `json:"at_ms"`
	Event    string `json:"event"`
	Issuer   string `json:"issuer"`
	Subject  string `json:"subject"`
	Hash     string `json:"revision_sha256"`
	Rule     string `json:"rule_id"`
	Config   string `json:"config_sha256"`
}
type checkpoint struct {
	At        int64  `json:"at_ms"`
	Count     int64  `json:"count"`
	Head      string `json:"head"`
	Signature []byte `json:"signature"`
}

func (p checkpoint) message() []byte {
	return fmt.Appendf(nil, "awaitok-audit-v1\n%d\n%d\n%s", p.At, p.Count, p.Head)
}

var errAudit = errors.New("audit verification failed")

func auditCommand(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	f := flag.NewFlagSet("audit", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	key := f.String("key", "", "dedicated signing key")
	pub := f.String("public-key", "", "trusted verification key")
	file := f.String("file", "", "audit JSONL")
	anchor := f.String("checkpoint", "", "signed checkpoint")
	live := f.Bool("live", false, "compare exported events to current database")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || *file == "" || *anchor == "" {
		return errUsage
	}
	if args[0] == "export" && *key != "" && *pub == "" && !*live {
		sk, err := os.ReadFile(*key)
		if err != nil || len(sk) != ed25519.PrivateKeySize || !bytes.Equal(sk, ed25519.NewKeyFromSeed(sk[:32])) {
			return errAudit
		}
		return exportAudit(*file, *anchor, sk)
	}
	if args[0] != "verify" || *key != "" || *pub == "" {
		return errUsage
	}
	pk, err := os.ReadFile(*pub)
	if err != nil || len(pk) != ed25519.PublicKeySize {
		return errAudit
	}
	raw, err := os.ReadFile(*anchor)
	var p checkpoint
	if err != nil || strict(raw, &p) != nil || !ed25519.Verify(pk, p.message(), p.Signature) {
		return errAudit
	}
	return verifyAudit(*file, p, *live)
}

func walkAudit(visit func(auditEvent) error) error {
	dbPath, err := filepath.Abs(filepath.Join(os.Getenv("AWAITOK_DATA_DIR"), "awaitok.db"))
	if err != nil {
		return err
	}
	u := url.URL{Scheme: "file", Path: dbPath, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT a.id,a.action_id,a.revision,a.at,a.event,a.issuer,a.subject,r.hash,
 coalesce(p.rule_id,''),coalesce(json_extract(CAST(r.envelope AS TEXT),'$.config_sha256'),'')
 FROM audit a JOIN revisions r ON r.action_id=a.action_id AND r.revision=a.revision
 LEFT JOIN policy_results p ON a.action_id=p.action_id ORDER BY a.id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var e auditEvent
		if err = rows.Scan(&e.ID, &e.Action, &e.Revision, &e.At, &e.Event, &e.Issuer, &e.Subject, &e.Hash, &e.Rule, &e.Config); err != nil {
			return err
		}
		if err = visit(e); err != nil {
			return err
		}
	}
	return rows.Err()
}
func exportAudit(file, anchor string, sk ed25519.PrivateKey) error {
	out, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.Remove(file)
		}
	}()
	p := checkpoint{At: time.Now().UnixMilli()}
	var prev [32]byte
	err = walkAudit(func(e auditEvent) error {
		row, err := json.Marshal(auditLine{fmt.Sprintf("%x", prev), e})
		if err != nil {
			return err
		}
		prev = sha256.Sum256(row)
		p.Count++
		_, err = out.Write(append(row, '\n'))
		return err
	})
	if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
		return err
	}
	p.Head = fmt.Sprintf("%x", prev)
	p.Signature = ed25519.Sign(sk, p.message())
	cp, err := os.OpenFile(anchor, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = errors.Join(json.NewEncoder(cp).Encode(p), cp.Sync(), cp.Close()); err != nil {
		_ = os.Remove(anchor)
		return err
	}
	complete = true
	return nil
}
func verifyAudit(file string, p checkpoint, live bool) error {
	in, err := os.Open(file)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	reader := bufio.NewReader(in)
	var prev [32]byte
	var checked int64
	check := func(expected *auditEvent) error {
		if checked == p.Count {
			return nil
		}
		row, err := reader.ReadBytes('\n')
		var e auditLine
		if err != nil || strict(row, &e) != nil || e.Previous != fmt.Sprintf("%x", prev) || expected != nil && e.auditEvent != *expected {
			return errAudit
		}
		prev = sha256.Sum256(row[:len(row)-1])
		checked++
		return nil
	}
	if live {
		if err = walkAudit(func(e auditEvent) error { return check(&e) }); err != nil || checked != p.Count {
			return errAudit
		}
	} else {
		for checked < p.Count {
			if err = check(nil); err != nil {
				return err
			}
		}
	}
	if _, err = reader.ReadByte(); err != io.EOF || p.Head != fmt.Sprintf("%x", prev) {
		return errAudit
	}
	return nil
}

type auditLine struct {
	Previous string `json:"previous"`
	auditEvent
}
