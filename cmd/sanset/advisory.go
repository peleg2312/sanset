package main

import (
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/peleg2312/sanset/internal/advisory"
	"github.com/peleg2312/sanset/internal/upgrade"
)

const advisoryUsage = `Usage (docs/advisories.md):
  sanset advisory-pack sample -dir DIR                write an example pack folder to start from
  sanset advisory-pack build -key FILE -dir DIR -version V [-name TEXT] [-by TEXT] [-notes TEXT] -out FILE.tar.gz
  sanset advisory-pack verify -keys FILE FILE.tar.gz|FILE.zip`

// runAdvisoryPack builds and checks advisory packs on the connected side,
// with the same signing key as the upgrade files.
func runAdvisoryPack(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(advisoryUsage)
	}
	switch args[0] {
	case "sample":
		fs := flag.NewFlagSet("advisory-pack sample", flag.ContinueOnError)
		dir := fs.String("dir", "", "folder to write (must not exist)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *dir == "" {
			return errors.New("-dir is required")
		}
		if err := os.Mkdir(*dir, 0o755); err != nil {
			return err
		}
		files := advisory.SampleFiles()
		names := make([]string, 0, len(files))
		for p := range files {
			names = append(names, p)
		}
		sort.Strings(names)
		for _, p := range names {
			dst := filepath.Join(*dir, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(dst, files[p], 0o644); err != nil {
				return err
			}
		}
		fmt.Fprintf(out, "wrote %d files to %s: edit rules.json, eos.json, docs.json and docs/, then build\n", len(names), *dir)
		return nil
	case "build":
		fs := flag.NewFlagSet("advisory-pack build", flag.ContinueOnError)
		keyFile := fs.String("key", "", "private key file (sanset release keygen)")
		dir := fs.String("dir", "", "pack folder")
		outFile := fs.String("out", "", "pack file to write (.tar.gz)")
		var m advisory.Manifest
		fs.StringVar(&m.Version, "version", "", "pack version, e.g. 2026-12-01 (newer replaces older)")
		fs.StringVar(&m.Name, "name", "Storage advisories", "pack name")
		fs.StringVar(&m.BuiltBy, "by", "", "who built it")
		fs.StringVar(&m.Notes, "notes", "", "notes shown on the Advisories page")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *keyFile == "" || *dir == "" || *outFile == "" || m.Version == "" {
			return errors.New("-key, -dir, -version and -out are required")
		}
		kb, err := os.ReadFile(*keyFile)
		if err != nil {
			return err
		}
		priv, err := upgrade.ParsePrivateKey(kb)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(*outFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		if err := advisory.Build(*dir, m, priv, f); err != nil {
			f.Close()
			os.Remove(*outFile)
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		return verifyPack(*outFile, []ed25519.PublicKey{priv.Public().(ed25519.PublicKey)}, out)
	case "verify":
		fs := flag.NewFlagSet("advisory-pack verify", flag.ContinueOnError)
		keysFile := fs.String("keys", "", "trusted public keys (release.pub)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *keysFile == "" || fs.NArg() != 1 {
			return errors.New("-keys and one pack file are required")
		}
		kb, err := os.ReadFile(*keysFile)
		if err != nil {
			return err
		}
		keys, err := upgrade.ParsePublicKeys(kb)
		if err != nil {
			return err
		}
		return verifyPack(fs.Arg(0), keys, out)
	}
	return errors.New(advisoryUsage)
}

// verifyPack reads a pack back the way SANset will.
func verifyPack(file string, keys []ed25519.PublicKey, out io.Writer) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	pk, err := advisory.Read(b, keys)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: %s %s, signed by key %s: %d rules, %d end-of-support rows, %d text docs\n",
		file, pk.Manifest.Name, pk.Manifest.Version, pk.Signer, len(pk.Rules), len(pk.EOS), len(pk.Docs))
	return nil
}
