// Command releasetest is test-bundle.sh's helper: it makes a throwaway
// release key and checks bundles with the real verifier (internal/upgrade),
// so the bundle scripts and the agent cannot drift apart.
//
//	releasetest keygen DIR          writes DIR/release.key and DIR/release.pub
//	releasetest verify PUB PATH     PATH: a bundle folder or a packed .tar.gz
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/peleg2312/sanset/internal/upgrade"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "releasetest:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	switch {
	case len(args) == 2 && args[0] == "keygen":
		pub, priv, err := upgrade.GenerateKey()
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(args[1], "release.key"), []byte(priv), 0o600); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(args[1], "release.pub"), []byte(pub), 0o644)
	case len(args) == 3 && args[0] == "verify":
		b, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		keys, err := upgrade.ParsePublicKeys(b)
		if err != nil {
			return err
		}
		var rel *upgrade.Release
		if st, err := os.Stat(args[2]); err != nil {
			return err
		} else if st.IsDir() {
			rel, err = upgrade.Verify(args[2], keys)
			if err != nil {
				return err
			}
		} else {
			tmp, err := os.MkdirTemp("", "releasetest")
			if err != nil {
				return err
			}
			defer os.RemoveAll(tmp)
			rel, err = upgrade.Open(args[2], filepath.Join(tmp, "r"), keys)
			if err != nil {
				return err
			}
		}
		fmt.Printf("%s: %s ok, %d files\n", args[2], rel.Version, len(rel.Files))
		return nil
	}
	return errors.New("usage: releasetest keygen DIR | verify PUB PATH")
}
