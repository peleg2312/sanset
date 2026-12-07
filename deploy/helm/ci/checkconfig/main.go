// Command checkconfig reads `helm template` output and checks that the
// rendered sanset config.yaml loads with the real config parser (unknown
// keys rejected), so the chart and the binary cannot drift apart.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/peleg2312/sanset/internal/config"
)

type doc struct {
	Kind     string                `yaml:"kind"`
	Metadata struct{ Name string } `yaml:"metadata"`
	Data     map[string]string     `yaml:"data"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "checkconfig:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: checkconfig rendered.yaml")
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	found := 0
	for {
		var d doc
		if err := dec.Decode(&d); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return fmt.Errorf("rendered YAML: %w", err)
		}
		if d.Kind != "ConfigMap" || !strings.HasSuffix(d.Metadata.Name, "-config") {
			continue
		}
		cfg, err := config.Parse([]byte(d.Data["config.yaml"]))
		if err != nil {
			return fmt.Errorf("%s: %w", d.Metadata.Name, err)
		}
		if cfg.Collector.PeerService == "" || cfg.API.CollectorURL == "" || cfg.Collector.VMAgentURL == "" {
			return fmt.Errorf("%s: in-cluster URLs not filled", d.Metadata.Name)
		}
		fmt.Printf("%s: ok, %d sources\n", d.Metadata.Name, len(cfg.Sources))
		found++
	}
	if found != 1 {
		return fmt.Errorf("want 1 sanset config, found %d", found)
	}
	return nil
}
