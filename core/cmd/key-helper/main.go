// Command key-helper is a standalone macOS key utility. Only its `scan`
// subcommand reads WeChat process memory (strictly read-only, root required);
// status/import/import-legacy work unprivileged.
package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/scan"
	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/wechat"
)

func main() {
	syscall.Umask(0o077)
	os.Exit(run(os.Args[1:]))
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: key-helper <command> [flags]

commands:
  status         show accounts, key counts and masked previews
  import-legacy  import keys from ~/.wechat-agent-bridge/macos_wechat_keys.json after page-1 verification
  import         import a raw key with --key <64-hex> [--wxid <id>] [--db <rel>]
  scan           root-only read-only WCDB XOR memory scan (requires SIP disabled)
  scan-image-key root-only read-only V2 image AES key memory scan (requires SIP disabled)`)
}

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return 2
	}
	cmd := args[0]
	rest := args[1:]
	switch cmd {
	case "help", "-h", "--help":
		usage()
		return 0
	case "status":
		return cmdStatus(rest)
	case "import-legacy":
		return cmdImportLegacy(rest)
	case "import":
		return cmdImport(rest)
	case "scan":
		return cmdScan(rest)
	case "scan-image-key":
		return cmdScanImageKey(rest)
	default:
		fmt.Fprintln(os.Stderr, "unknown command:", cmd)
		usage()
		return 2
	}
}

func secretStore(home config.Home) (secrets.Store, error) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WX_TODO_SECRET_BACKEND"))) {
	case "", "keychain":
		return secrets.NewKeychainStore(), nil
	case "memory":
		return secrets.NewMemoryStore(), nil
	case "file":
		path := strings.TrimSpace(os.Getenv("WX_TODO_SECRET_FILE"))
		if path == "" {
			path = filepath.Join(home.Root, "secrets.json")
		}
		return secrets.NewFileStore(path)
	default:
		return nil, fmt.Errorf("unsupported WX_TODO_SECRET_BACKEND")
	}
}

func newService(home config.Home, sec secrets.Store, root string) *wechat.Service {
	if strings.TrimSpace(root) == "" {
		root = wechat.DefaultAccountsRoot()
	}
	return wechat.NewService(wechat.ServiceOptions{
		WeChatRoot:    root,
		DecryptedRoot: home.DecryptedDir,
		SnapshotRoot:  home.SnapshotRoot,
		Keys:          sec,
	})
}

func cmdStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	var wxid, root string
	var asJSON bool
	fs.StringVar(&wxid, "wxid", "", "WeChat account id")
	fs.StringVar(&root, "wechat-root", "", "override xwechat_files root")
	fs.BoolVar(&asJSON, "json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	home, err := config.ResolveHome("")
	if err != nil {
		fmt.Fprintln(os.Stderr, "resolve home:", err)
		return 1
	}
	sec, err := secretStore(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	svc := newService(home, sec, root)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	report, err := svc.Status(ctx, wxid)
	if err != nil {
		fmt.Fprintln(os.Stderr, "status failed:", err)
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
		return 0
	}
	fmt.Printf("available: %v\n", report.Available)
	fmt.Printf("account: %s\n", report.Account)
	for _, acc := range report.Accounts {
		fmt.Printf("- %s: core_dbs=%d keys=%d decrypted=%d\n", acc.Wxid, acc.CoreDBCount, acc.KeyCount, len(acc.DecryptedDBs))
		rels := make([]string, 0, len(acc.KeysMasked))
		for rel := range acc.KeysMasked {
			rels = append(rels, rel)
		}
		sort.Strings(rels)
		for _, rel := range rels {
			fmt.Printf("    %s -> %s\n", rel, acc.KeysMasked[rel])
		}
	}
	fmt.Printf("message: %s\n", report.Message)
	return 0
}

func cmdImportLegacy(args []string) int {
	fs := flag.NewFlagSet("import-legacy", flag.ContinueOnError)
	var path, root string
	var asJSON bool
	fs.StringVar(&path, "path", "", "legacy keys JSON path")
	fs.StringVar(&root, "wechat-root", "", "override xwechat_files root")
	fs.BoolVar(&asJSON, "json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(path) == "" {
		path = secrets.DefaultLegacyKeysPath()
	}
	if strings.TrimSpace(root) == "" {
		root = wechat.DefaultAccountsRoot()
	}
	home, err := config.ResolveHome("")
	if err != nil {
		fmt.Fprintln(os.Stderr, "resolve home:", err)
		return 1
	}
	sec, err := secretStore(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := secrets.ImportLegacyKeysFile(ctx, path, sec, secrets.WithWeChatRoot(root))
	if err != nil {
		fmt.Fprintln(os.Stderr, "import-legacy failed:", err)
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
	} else {
		fmt.Printf("%s\n", res.Message)
		for _, acc := range res.Accounts {
			fmt.Printf("- %s: imported=%d verified=%v rejected=%v missing=%v\n",
				acc.Account, acc.Imported, acc.VerifiedDBs, acc.RejectedDBs, acc.MissingDBs)
			if acc.Error != "" {
				fmt.Printf("  error: %s\n", acc.Error)
			}
		}
	}
	if res.Imported > 0 && res.Rejected == 0 {
		return 0
	}
	if res.Imported > 0 {
		return 0
	}
	return 1
}

func normalizeImportKey(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, "'\"")
	s = strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X")
	s = strings.ToLower(s)
	if len(s) == 96 {
		s = s[:64]
	}
	if len(s) != 64 {
		return "", errors.New("key must be 64 hex chars")
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", errors.New("key must be valid hex")
	}
	return s, nil
}

func cmdImport(args []string) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	var key, wxid, dbRel, root string
	var asJSON bool
	fs.StringVar(&key, "key", "", "raw 32-byte database key (64 hex chars)")
	fs.StringVar(&wxid, "wxid", "", "WeChat account id")
	fs.StringVar(&dbRel, "db", "", "specific db_storage-relative database path")
	fs.StringVar(&root, "wechat-root", "", "override xwechat_files root")
	fs.BoolVar(&asJSON, "json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	normKey, err := normalizeImportKey(key)
	if err != nil {
		fmt.Fprintln(os.Stderr, "invalid --key:", err)
		return 1
	}
	home, err := config.ResolveHome("")
	if err != nil {
		fmt.Fprintln(os.Stderr, "resolve home:", err)
		return 1
	}
	sec, err := secretStore(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	svc := newService(home, sec, root)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	acc, err := svc.ResolveAccount(wxid)
	if err != nil {
		fmt.Fprintln(os.Stderr, "resolve WeChat account failed:", err)
		return 1
	}
	verified := map[string]string{}
	if strings.TrimSpace(dbRel) != "" {
		rel := strings.ReplaceAll(strings.TrimSpace(dbRel), "\\", "/")
		for strings.HasPrefix(rel, "./") {
			rel = rel[2:]
		}
		if !wechat.IsCoreDB(rel) {
			fmt.Fprintln(os.Stderr, "only core WeChat databases are supported (contact/contact.db, session/session.db, message/message_<N>.db)")
			return 1
		}
		path := acc.DBPath(rel)
		ok, verr := wechat.VerifyKeyFile(normKey, path)
		if verr != nil || !ok {
			fmt.Fprintln(os.Stderr, "key did not verify against", rel)
			return 1
		}
		verified[rel] = normKey
	} else {
		dbs, lerr := wechat.ListCoreDBs(acc.DBStorageDir)
		if lerr != nil {
			fmt.Fprintln(os.Stderr, "list databases failed:", lerr)
			return 1
		}
		for _, db := range dbs {
			if ok, verr := wechat.VerifyKeyFile(normKey, db.Path); verr == nil && ok {
				verified[db.Rel] = normKey
			}
		}
	}
	if len(verified) == 0 {
		fmt.Fprintln(os.Stderr, "key did not verify against any WeChat core database")
		return 1
	}
	if err := sec.SaveWeChatKeys(ctx, acc.Wxid, verified); err != nil {
		fmt.Fprintln(os.Stderr, "save verified keys failed")
		return 1
	}
	saved := make([]string, 0, len(verified))
	for rel := range verified {
		saved = append(saved, rel)
	}
	sort.Strings(saved)
	if asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"ok":     true,
			"wxid":   acc.Wxid,
			"saved":  saved,
			"masked": secrets.MaskKey(normKey),
		})
	} else {
		fmt.Printf("verified and saved keys for %d database(s): %s\n", len(saved), strings.Join(saved, ", "))
	}
	return 0
}

func imageKeyStoreString(key []byte) string {
	printable := len(key) > 0
	for _, b := range key {
		if b < 0x20 || b > 0x7e {
			printable = false
			break
		}
	}
	if printable {
		return string(key)
	}
	return hex.EncodeToString(key)
}

// maskImageKeyCLI redacts a derived V2 image AES key for key-helper stdout.
// It reveals at most 2 prefix + 2 suffix characters (e.g. "0c****91"), and
// only "****" for keys shorter than 8 characters or non-printable bytes.
func maskImageKeyCLI(s string) string {
	k := strings.TrimSpace(s)
	if len(k) < 8 {
		return "****"
	}
	for i := 0; i < len(k); i++ {
		if k[i] < 0x20 || k[i] > 0x7e {
			return "****"
		}
	}
	return k[:2] + "****" + k[len(k)-2:]
}

func cmdScanImageKey(args []string) int {
	fs := flag.NewFlagSet("scan-image-key", flag.ContinueOnError)
	var wxid, root string
	var asJSON bool
	fs.StringVar(&wxid, "wxid", "", "WeChat account id")
	fs.StringVar(&root, "wechat-root", "", "override xwechat_files root")
	fs.BoolVar(&asJSON, "json", false, "print sanitized JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	wechatRoot := root
	if strings.TrimSpace(wechatRoot) == "" {
		wechatRoot = wechat.DefaultAccountsRoot()
	}
	acc, err := wechat.PickAccount(wechatRoot, wxid)
	if err != nil {
		fmt.Fprintln(os.Stderr, "resolve WeChat account failed")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// Step 1: Strictly read-only offline derivation via WeChat kvcomm statistic
	// filenames (no sudo, no root, no process memory access required).
	if offline, oerr := wechat.DeriveV2ImageKeyOffline(wechatRoot, acc); oerr == nil && offline != nil && len(offline.Key16) == 16 {
		stored := imageKeyStoreString(offline.Key16)
		home, herr := config.ResolveHome("")
		if herr != nil {
			fmt.Fprintln(os.Stderr, "resolve home:", herr)
			return 1
		}
		sec, serr := secretStore(home)
		if serr != nil {
			fmt.Fprintln(os.Stderr, serr)
			return 1
		}
		if err := sec.SetWeChatImageKey(ctx, acc.Wxid, stored); err != nil {
			fmt.Fprintln(os.Stderr, "save image key failed")
			return 1
		}
		masked := maskImageKeyCLI(stored)
		if asJSON {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
				"ok":                 true,
				"wxid":               acc.Wxid,
				"method":             offline.Method,
				"image_key_masked":   masked,
				"templates_verified": offline.TemplatesVerified,
				"message":            fmt.Sprintf("verified WeChat V2 image AES key offline against %d template(s)", offline.TemplatesVerified),
			})
		} else {
			fmt.Printf("verified WeChat V2 image AES key offline against %d template(s)\n", offline.TemplatesVerified)
			fmt.Printf("wxid=%s method=%s image_key=%s templates=%d saved=1\n",
				acc.Wxid, offline.Method, masked, offline.TemplatesVerified)
		}
		return 0
	}

	// Step 2: Fallback to root-only memory scan when offline derivation did not match.
	if os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, "offline V2 image key derivation did not match; memory scan fallback requires root:", scan.ErrNotRoot.Error())
		return 1
	}
	attachDir := filepath.Join(acc.AccountDir, "msg", "attach")
	res, serr := scan.ScanImageKey(ctx, attachDir, scan.ImageScanOptions{})
	if serr != nil {
		fmt.Fprintln(os.Stderr, "scan-image-key failed:", serr)
		return 1
	}
	if res == nil || !res.OK || len(res.Key) != 16 {
		msg := "no matching V2 image AES key found"
		if res != nil && res.Message != "" {
			msg = res.Message
		}
		if asJSON && res != nil {
			_ = json.NewEncoder(os.Stdout).Encode(res)
		} else if res != nil {
			fmt.Fprintf(os.Stderr, "%s (regions=%d scanned_mb=%.1f candidates=%d elapsed_ms=%d)\n",
				msg, res.RegionsScanned, float64(res.BytesScanned)/(1024*1024), res.CandidatesTested, res.ElapsedMS)
			fmt.Fprintln(os.Stderr, "hint: open any chat with an encrypted image in WeChat once so the image key is loaded into memory, then re-run")
		} else {
			fmt.Fprintln(os.Stderr, msg)
		}
		return 1
	}
	stored := imageKeyStoreString(res.Key)
	home, err := config.ResolveHome("")
	if err != nil {
		fmt.Fprintln(os.Stderr, "resolve home:", err)
		return 1
	}
	sec, err := secretStore(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := sec.SetWeChatImageKey(ctx, acc.Wxid, stored); err != nil {
		fmt.Fprintln(os.Stderr, "save image key failed")
		return 1
	}
	masked := maskImageKeyCLI(stored)
	if asJSON {
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"ok":                 true,
			"wxid":               acc.Wxid,
			"image_key_masked":   masked,
			"templates_verified": res.TemplatesVerified,
			"regions_scanned":    res.RegionsScanned,
			"bytes_scanned":      res.BytesScanned,
			"candidates_tested":  res.CandidatesTested,
			"elapsed_ms":         res.ElapsedMS,
			"message":            res.Message,
		})
	} else {
		fmt.Printf("%s\n", res.Message)
		fmt.Printf("wxid=%s image_key=%s templates=%d regions=%d scanned_mb=%.1f candidates=%d elapsed_ms=%d saved=1\n",
			acc.Wxid, masked, res.TemplatesVerified, res.RegionsScanned,
			float64(res.BytesScanned)/(1024*1024), res.CandidatesTested, res.ElapsedMS)
	}
	return 0
}

func cmdScan(args []string) int {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	var wxid, root string
	var pid int
	var asJSON bool
	fs.StringVar(&wxid, "wxid", "", "WeChat account id")
	fs.StringVar(&root, "wechat-root", "", "override xwechat_files root")
	fs.IntVar(&pid, "pid", 0, "override WeChat main process pid")
	fs.BoolVar(&asJSON, "json", false, "print sanitized JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := scan.Scan(ctx, scan.ScanOptions{Wxid: wxid, WeChatRoot: root, PID: pid})
	if err != nil {
		fmt.Fprintln(os.Stderr, "scan failed:", err)
		return 1
	}
	if !res.OK || len(res.Keys) == 0 {
		fmt.Fprintln(os.Stderr, res.Message)
		return 1
	}
	home, err := config.ResolveHome("")
	if err != nil {
		fmt.Fprintln(os.Stderr, "resolve home:", err)
		return 1
	}
	sec, err := secretStore(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := sec.SaveWeChatKeys(ctx, res.Wxid, res.Keys); err != nil {
		fmt.Fprintln(os.Stderr, "save scanned keys failed")
		return 1
	}
	if asJSON {
		// ScanResult intentionally never serializes raw Keys.
		_ = json.NewEncoder(os.Stdout).Encode(res)
	} else {
		fmt.Printf("%s\n", res.Message)
		fmt.Printf("wxid=%s zones: regions=%d scanned_mb=%.1f candidates=%d xor_hits=%d elapsed_ms=%d saved=%d\n",
			res.Wxid, res.Regions, float64(res.ScannedBytes)/(1024*1024), res.Candidates, res.XORHits, res.ElapsedMS, len(res.Keys))
	}
	return 0
}
