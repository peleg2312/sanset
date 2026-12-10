package main

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/peleg2312/sanset/internal/advisory"
	"github.com/peleg2312/sanset/internal/interop"
	"github.com/peleg2312/sanset/internal/upgrade"
)

const interopUsage = `Usage (docs/interop.md):
  sanset interop-pack sample -dir DIR                write an example pack folder to start from
  sanset interop-pack build -key FILE -dir DIR -version V [-name TEXT] [-by TEXT] [-notes TEXT] -out FILE.tar.gz
  sanset interop-pack verify -keys FILE FILE.tar.gz|FILE.zip
  sanset interop-pack convert FILE.csv|FILE.json     read a CSV or Broadcom export and print the rows as pack JSON`

// runInteropPack builds, checks and converts interop packs on the
// connected side, with the same signing key as advisory packs and upgrades.
func runInteropPack(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(interopUsage)
	}
	switch args[0] {
	case "sample":
		fs := flag.NewFlagSet("interop-pack sample", flag.ContinueOnError)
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
		files := interop.SampleFiles()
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
		fmt.Fprintf(out, "wrote %d files to %s: edit interop.json, interop/*.csv, vcg/ and docs/, then build\n", len(names), *dir)
		return nil
	case "build":
		fs := flag.NewFlagSet("interop-pack build", flag.ContinueOnError)
		keyFile := fs.String("key", "", "private key file (sanset release keygen)")
		dir := fs.String("dir", "", "pack folder")
		outFile := fs.String("out", "", "pack file to write (.tar.gz)")
		var m advisory.Manifest
		fs.StringVar(&m.Version, "version", "", "pack version, e.g. 2026-12-01 (newer replaces older)")
		fs.StringVar(&m.Name, "name", "Interop lists", "pack name")
		fs.StringVar(&m.BuiltBy, "by", "", "who built it")
		fs.StringVar(&m.Notes, "notes", "", "notes shown on the Interop page")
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
		if _, err := interop.Build(*dir, m, priv, f); err != nil {
			f.Close()
			os.Remove(*outFile)
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		return verifyInteropPack(*outFile, []ed25519.PublicKey{priv.Public().(ed25519.PublicKey)}, out)
	case "verify":
		fs := flag.NewFlagSet("interop-pack verify", flag.ContinueOnError)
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
		return verifyInteropPack(fs.Arg(0), keys, out)
	case "convert":
		if len(args) != 2 {
			return errors.New(interopUsage)
		}
		b, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		res, err := interop.Import(filepath.Base(args[1]), b)
		if err != nil {
			return err
		}
		for _, p := range res.Problems {
			fmt.Fprintln(os.Stderr, "left out:", p)
		}
		if len(res.Ignored) > 0 {
			fmt.Fprintln(os.Stderr, "columns not used:", res.Ignored)
		}
		fmt.Fprintf(os.Stderr, "%s: %s, %d rows, %d left out\n", args[1], res.Format, len(res.Rows), len(res.Problems))
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res.Rows)
	}
	return errors.New(interopUsage)
}

// verifyInteropPack reads a pack back the way SANset will.
func verifyInteropPack(file string, keys []ed25519.PublicKey, out io.Writer) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	pk, err := interop.Read(b, keys)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: %s %s, signed by key %s: %d rows, %d text docs, %d rows left out\n",
		file, pk.Manifest.Name, pk.Manifest.Version, pk.Signer, len(pk.Rows), len(pk.Docs), len(pk.Problems))
	for _, f := range pk.Files {
		fmt.Fprintf(out, "  %s (%s): %d rows, %d left out\n", f.Name, f.Format, f.Rows, f.Problems)
	}
	for _, p := range pk.Problems {
		fmt.Fprintln(out, "  left out:", p)
	}
	return nil
}
