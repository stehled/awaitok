package main

import (
	"awaitok/internal/activity"
	"awaitok/internal/catalog"
	"awaitok/pkg/schema"
	"awaitok/pkg/webhook"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

var version = "dev"

func main() {
	// Keep third-party transport diagnostics out of both service and CLI streams.
	slog.SetDefault(slog.New(slog.DiscardHandler))
	err := activity.Run(func() error { return run(os.Args[1:]) })
	if err == nil {
		return
	}
	switch {
	case len(os.Args) > 1 && os.Args[1] == "serve":
		activity.Log(slog.LevelError, "service", "service_failed", slog.String("reason", diagnostic(err)))
	case err == errUsage || len(os.Args) > 1 && os.Args[1] == "test-executor":
		// Usage and conformance diagnostics are fixed strings.
		fmt.Fprintln(os.Stderr, err)
	default:
		fmt.Fprintln(os.Stderr, diagnostic(err))
	}
	os.Exit(1)
}

func run(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "verify-delivery":
			if len(args) != 1 {
				return errUsage
			}
			return verifyDelivery(os.Stdin, os.Stdout)
		case "configure":
			if len(args) != 2 {
				return errUsage
			}
			return configure(args[1], os.Stdin, os.Stdout)
		case "playground":
			if len(args) != 2 {
				return errUsage
			}
			return playground(args[1], os.Stdout)
		case "audit":
			return auditCommand(args[1:])
		case "contracts":
			return contracts(args[1:], os.Stdout, contractClient())
		case "test-rules":
			return testRules(args[1:], os.Stdout)
		case "files":
			if len(args) == 2 && args[1] == "reconcile" {
				return reconcileFiles(os.Getenv("AWAITOK_DATA_DIR"), os.Stdout)
			}
			return errUsage
		case "healthcheck":
			if len(args) == 1 {
				return healthcheck("")
			}
			if len(args) == 2 {
				return healthcheck(args[1])
			}
			return errUsage
		case "setup":
			return setup(args[1:])
		case "doctor":
			return doctor(args[1:])
		case "demo":
			if len(args) == 1 {
				return demo(false)
			}
			if len(args) == 2 && args[1] == "--container" {
				return demo(true)
			}
			return errUsage
		}
	}
	if len(args) == 2 && args[0] == "schema" {
		data, err := schema.Read(args[1])
		if err != nil {
			return errUsage
		}
		_, err = os.Stdout.Write(data)
		return err
	}
	if len(args) > 0 && args[0] == "test-executor" {
		return testExecutor(args[1:])
	}
	if len(args) == 3 && args[0] == "backup" && args[1] == "--output" {
		return backup(args[2])
	}
	if len(args) > 0 && args[0] == "evaluate" {
		return evaluate(args[1:])
	}
	alg := webhook.MLDSA44
	if len(args) >= 3 && (args[0] == "keygen" || args[0] == "export-public") && args[1] == "--alg" {
		alg = args[2]
		if alg != webhook.MLDSA44 && alg != webhook.Ed25519 {
			return fmt.Errorf("unsupported signing algorithm")
		}
		args = append(args[:1], args[3:]...)
	}
	if len(args) == 3 && args[0] == "keygen" {
		return generateKeys(alg, args[1], args[2])
	}
	if len(args) == 2 && args[0] == "export-public" {
		return exportPublic(alg, args[1])
	}
	if len(args) == 1 && args[0] == "version" {
		fmt.Println("awaitok", version)
		return nil
	}
	if len(args) == 1 || len(args) == 2 {
		switch args[0] {
		case "init":
			dir := "."
			if len(args) == 2 {
				dir = args[1]
			}
			return catalog.Init(dir)
		case "serve":
			path := "deployment.json"
			if len(args) == 2 {
				path = args[1]
			}
			return serve(path)
		case "validate":
			path := "deployment.json"
			if len(args) == 2 {
				path = args[1]
			}
			deployment, err := catalog.Load(path)
			if err != nil {
				return err
			}
			for _, a := range deployment.Actions {
				fmt.Println(a.ToolName())
			}
			if len(deployment.WorkflowActions) > 0 {
				fmt.Println("list_action_types\nvalidate_workflow\npropose_workflow\nget_workflow\nwithdraw_workflow")
			}
			return nil
		}
	}
	return errUsage
}

var errUsage = errors.New("usage: awaitok verify-delivery | configure NEW_DIR | playground success|timeout|soft_fail|hard_fail|files | setup [--non-interactive] [--dir PATH] | doctor [--json] [deployment.json] | healthcheck [deployment.json] | demo | test-executor --url URL --contract FILE --payload FILE [--profile PROFILE] | files reconcile | backup --output FILE | audit export|verify | contracts discover|sign|install|verify|outdated | test-rules [--config FILE] DIR | evaluate --type TYPE --payload FILE [--role ROLE | --issuer URL --subject ID] | keygen [--alg ALGORITHM] PRIVATE PUBLIC | export-public [--alg ALGORITHM] PRIVATE | schema deployment|contract|notification|manifest|rule-test | version | init [dir] | validate [deployment.json] | serve [deployment.json]")

// Only emit known categories. Nested configuration and transport errors may
// contain arbitrary input, file names or credentials.
func diagnostic(err error) string {
	switch {
	case errors.Is(err, errAudit), errors.Is(err, errImport), errors.Is(err, errRuleSuite):
		return err.Error()
	case errors.Is(err, errFileFindings):
		return errFileFindings.Error()
	case errors.Is(err, os.ErrNotExist):
		return "file not found"
	case errors.Is(err, os.ErrPermission):
		return "permission denied"
	case errors.Is(err, os.ErrExist):
		return "file already exists"
	}
	message := err.Error()
	for _, category := range []string{
		"invalid SENTRY_DSN", "worker panic", "cannot read ml-dsa-44 signing key", "cannot read ed25519 signing key", "hybrid keys require distinct IDs",
		"unsupported signing algorithm", "duplicate JSON key", "tool name collision", "sha256 mismatch", "contract type mismatch",
		"invalid edit path", "invalid field order path", "unknown role", "unknown action type", "unknown connection", "invalid destination", "invalid access",
		"unsafe API key header", "approval requires identity or role", "invalid UTF-8", "cannot create deployment.json",
	} {
		if strings.Contains(message, category) {
			return category
		}
	}
	for _, field := range []string{
		"signature_profile", "ed25519", "ml-dsa-44", "max_attempts", "timeout_seconds", "approval_ttl_seconds",
		"additionalProperties", "$ref", "format", "version", "connections", "audience", "listen", "host", "type", "role",
		"notifications", "rules", "retention", "deployment.json",
	} {
		if strings.Contains(strings.ToLower(message), strings.ToLower(field)) {
			return "check " + field
		}
	}
	return "operation failed"
}
