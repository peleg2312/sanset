package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/upgrade"
)

// upgradeAlias turns `sanset-upgrade apply|status|rollback ...` into
// `sanset upgrade ...`: the agent binary is installed under that name.
func upgradeAlias(args []string) []string {
	if len(args) < 2 || filepath.Base(args[0]) != "sanset-upgrade" {
		return args
	}
	switch args[1] {
	case "apply", "status", "rollback":
		return append([]string{args[0], "upgrade"}, args[1:]...)
	}
	return args
}

// parseInterspersed parses flags that may come before or after the
// positional arguments (`apply FILE -force`).
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos, args = append(pos, args[0]), args[1:]
	}
}

func runUpgradeAgent(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("upgrade-agent", flag.ContinueOnError)
	cfgPath := fs.String("config", upgrade.DefaultAgentConfig, "agent config file")
	listen := fs.String("listen", "", "listen address (default: this node's IP and 127.0.0.1, on the port from the config)")
	node := fs.String("node", "", "this node's Kubernetes name (default from the config, else the hostname)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := upgrade.LoadAgentConfig(*cfgPath)
	if err != nil {
		return err
	}
	if *listen != "" {
		cfg.Listen = *listen
	}
	if *node != "" {
		cfg.NodeName = *node
	}
	return upgrade.NewAgent(cfg, nil, version).Run(ctx)
}

const upgradeUsage = `Usage:
  sanset upgrade apply FILE [-allow-downgrade] [-force] [-follow=false]
  sanset upgrade status [-follow]
  sanset upgrade rollback
(also: sanset-upgrade apply|status|rollback ...)`

func runUpgrade(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(upgradeUsage)
	}
	cmd := args[0]
	fs := flag.NewFlagSet("upgrade "+cmd, flag.ContinueOnError)
	cfgPath := fs.String("config", upgrade.DefaultAgentConfig, "agent config file (port, token)")
	by := fs.String("by", whoAmI(), "name shown in the status and history")
	follow := fs.Bool("follow", cmd != "status", "show the steps until the run ends")
	every := fs.Duration("every", 2*time.Second, "how often -follow asks")
	downgrade := fs.Bool("allow-downgrade", false, "install an older version (support only; use rollback)")
	force := fs.Bool("force", false, "skip the oldest-version rule (support only)")
	pos, err := parseInterspersed(fs, args[1:])
	if err != nil {
		return err
	}
	cfg, err := upgrade.LoadAgentConfig(*cfgPath)
	if err != nil {
		return err
	}
	cl, err := upgrade.LocalClient(ctx, cfg, nil)
	if err != nil {
		return err
	}
	var st *upgrade.Status
	switch cmd {
	case "apply":
		if len(pos) != 1 {
			return errors.New(upgradeUsage)
		}
		f, err := os.Open(pos[0])
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "sending %s (%.1f GB) to the upgrade agent; it checks the signature first\n", pos[0], float64(info.Size())/1e9)
		st, err = cl.Upload(ctx, f, info.Size(), upgrade.UploadOptions{By: *by, AllowDowngrade: *downgrade, Force: *force})
		if err != nil {
			return err
		}
	case "status":
		if st, err = cl.Status(ctx); err != nil {
			return err
		}
	case "rollback":
		if st, err = cl.Rollback(ctx, *by); err != nil {
			return err
		}
	default:
		return errors.New(upgradeUsage)
	}
	last := printStatus(out, st, "")
	if *follow {
		for st.Running() {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(*every):
			}
			next, err := cl.Status(ctx)
			if err != nil {
				fmt.Fprintf(out, "  (agent not answering: %v)\n", err)
				continue
			}
			st = next
			last = printStatus(out, st, last)
		}
	}
	if cmd != "status" && !st.Running() {
		switch {
		case cmd == "apply" && st.State != upgrade.StateDone,
			cmd == "rollback" && st.State != upgrade.StateRolledBack:
			return fmt.Errorf("%s ended %s", cmd, st.State)
		}
	}
	return nil
}

func whoAmI() string {
	for _, k := range []string{"SUDO_USER", "USER"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// printStatus writes the status as a checklist, unless it reads the same
// as last time. It returns what it would print.
func printStatus(out io.Writer, st *upgrade.Status, last string) string {
	s := formatStatus(st)
	if s != last {
		if last != "" {
			fmt.Fprintln(out)
		}
		fmt.Fprint(out, s)
	}
	return s
}

func formatStatus(st *upgrade.Status) string {
	var b strings.Builder
	if st.State == upgrade.StateIdle || st.Target == "" {
		fmt.Fprintf(&b, "SANset %s installed", orDash(st.Installed))
		if st.Previous != "" {
			fmt.Fprintf(&b, " (previous %s)", st.Previous)
		}
		b.WriteString(". No upgrade running.\n")
	} else {
		from := st.Installed
		if n := len(st.History); !st.Running() && n > 0 && st.History[n-1].To == st.Target && st.History[n-1].From != "" {
			from = st.History[n-1].From // finished: installed is already the target
		}
		fmt.Fprintf(&b, "SANset %s to %s: %s", orDash(from), st.Target, strings.ReplaceAll(st.State, "_", " "))
		var who []string
		if st.By != "" {
			who = append(who, "by "+st.By)
		}
		if st.Leader != "" {
			who = append(who, "led by "+st.Leader)
		}
		if len(who) > 0 {
			fmt.Fprintf(&b, " (%s)", strings.Join(who, ", "))
		}
		b.WriteString("\n")
	}
	width := 0
	for _, s := range st.Steps {
		width = max(width, len(s.Name))
	}
	for _, s := range st.Steps {
		mark := map[string]string{
			upgrade.StepDone: "[x]", upgrade.StepRunning: "[>]", upgrade.StepFailed: "[!]",
			upgrade.StepSkipped: "[-]", upgrade.StepPending: "[ ]",
		}[s.State]
		line := fmt.Sprintf("  %s %-*s  %s", mark, width, s.Name, s.Detail)
		b.WriteString(strings.TrimRight(line, " ") + "\n")
	}
	if st.Error != "" {
		fmt.Fprintf(&b, "Error: %s\n", st.Error)
	}
	if st.State == upgrade.StateIdle && len(st.History) > 0 {
		h := st.History[len(st.History)-1]
		fmt.Fprintf(&b, "Last: %s to %s, %s, %s\n", orDash(h.From), h.To, strings.ReplaceAll(h.Result, "_", " "), h.At)
	}
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

const releaseUsage = `Usage:
  sanset release keygen -out NAME
  sanset release sign -key FILE -dir DIR -version V [-min-from V] [-chart F] [-images F]
                      [-image-list FILE] [-binary F] [-helm F] [-k3s V] [-schema N] [-notes TEXT]
  sanset release verify -keys FILE DIR|FILE`

func runRelease(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(releaseUsage)
	}
	switch args[0] {
	case "keygen":
		return releaseKeygen(args[1:], out)
	case "sign":
		return releaseSign(args[1:], out)
	case "verify":
		return releaseVerify(args[1:], out)
	}
	return errors.New(releaseUsage)
}

func releaseKeygen(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("release keygen", flag.ContinueOnError)
	name := fs.String("out", "", "writes NAME.pub and NAME.key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" {
		return errors.New("-out is required")
	}
	pub, priv, err := upgrade.GenerateKey()
	if err != nil {
		return err
	}
	// O_EXCL: never overwrite a signing key.
	for _, f := range []struct {
		path string
		data string
		mode os.FileMode
	}{{*name + ".key", priv, 0o600}, {*name + ".pub", pub, 0o644}} {
		fh, err := os.OpenFile(f.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, f.mode)
		if err != nil {
			return err
		}
		_, err = fh.WriteString(f.data)
		if cerr := fh.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	keys, _ := upgrade.ParsePublicKeys([]byte(pub))
	fmt.Fprintf(out, "key %s: %s.pub (install on the nodes), %s.key (keep off the site)\n", upgrade.KeyID(keys[0]), *name, *name)
	return nil
}

func releaseSign(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("release sign", flag.ContinueOnError)
	keyFile := fs.String("key", "", "private key file")
	dir := fs.String("dir", "", "release folder")
	var rel upgrade.Release
	fs.StringVar(&rel.Version, "version", "", "release version, e.g. v1.5.0")
	fs.StringVar(&rel.MinUpgradeFrom, "min-from", "", "oldest installed version that may upgrade to this one")
	fs.StringVar(&rel.Chart, "chart", "", "Helm chart file, relative to -dir")
	fs.StringVar(&rel.Images, "images", "", "image archive, relative to -dir")
	imageList := fs.String("image-list", "", "file with the image names in the archive, one per line")
	fs.StringVar(&rel.Binary, "binary", "", "sanset binary, relative to -dir (e.g. bin/sanset)")
	fs.StringVar(&rel.Helm, "helm", "", "helm binary, relative to -dir (e.g. bin/helm)")
	fs.StringVar(&rel.K3s, "k3s", "", "bundled k3s version (k3s/k3s in -dir)")
	fs.IntVar(&rel.TopologySchema, "schema", 0, "topology schema version")
	fs.StringVar(&rel.Notes, "notes", "", "release notes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *keyFile == "" || *dir == "" || rel.Version == "" {
		return errors.New("-key, -dir and -version are required")
	}
	if *imageList != "" {
		b, err := os.ReadFile(*imageList)
		if err != nil {
			return err
		}
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
				rel.ImageList = append(rel.ImageList, l)
			}
		}
	}
	kb, err := os.ReadFile(*keyFile)
	if err != nil {
		return err
	}
	priv, err := upgrade.ParsePrivateKey(kb)
	if err != nil {
		return err
	}
	// Old signature files would be counted as release files.
	os.Remove(filepath.Join(*dir, upgrade.ManifestName))
	os.Remove(filepath.Join(*dir, upgrade.SigName))
	if err := upgrade.Sign(*dir, rel, priv); err != nil {
		return err
	}
	fmt.Fprintf(out, "signed %s %s in %s\n", upgrade.Product, rel.Version, *dir)
	return nil
}

func releaseVerify(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("release verify", flag.ContinueOnError)
	keysFile := fs.String("keys", "/etc/sanset/release.pub", "trusted public keys")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New(releaseUsage)
	}
	kb, err := os.ReadFile(*keysFile)
	if err != nil {
		return err
	}
	keys, err := upgrade.ParsePublicKeys(kb)
	if err != nil {
		return err
	}
	target := pos[0]
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	dir := target
	var rel *upgrade.Release
	if info.IsDir() {
		rel, err = upgrade.Verify(dir, keys)
	} else {
		tmp, terr := os.MkdirTemp("", "sanset-verify-")
		if terr != nil {
			return terr
		}
		defer os.RemoveAll(tmp)
		dir = filepath.Join(tmp, "r")
		rel, err = upgrade.Open(target, dir, keys)
	}
	if err != nil {
		return err
	}
	_, signer, _ := upgrade.VerifyManifest(dir, keys)
	fmt.Fprintf(out, "ok: %s %s signed by key %s, %d files", rel.Product, rel.Version, signer, len(rel.Files))
	if rel.MinUpgradeFrom != "" {
		fmt.Fprintf(out, ", upgrades from %s or newer", rel.MinUpgradeFrom)
	}
	if rel.K3s != "" {
		fmt.Fprintf(out, ", k3s %s", rel.K3s)
	}
	fmt.Fprintln(out)
	return nil
}
