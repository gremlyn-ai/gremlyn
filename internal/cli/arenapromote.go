package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

const maxConfig = 4 << 20

func NewArenaPromoteCmd() *cobra.Command {
	var (
		into  string
		as    string
		force bool
	)
	cmd := &cobra.Command{
		Use:   "promote <report.json> <scenario> --into <arena.yaml>",
		Short: "Freeze a scenario of a report, with the seed, prompt and payload it ran with, into a config",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if into == "" {
				return errors.New("--into is required: the arena config the scenario is added to")
			}
			report, err := readCIResult(args[0])
			if err != nil {
				return err
			}
			var found *ScenarioResult
			for i := range report.Scenarios {
				if report.Scenarios[i].Name == args[1] {
					found = &report.Scenarios[i]
				}
			}
			switch {
			case found == nil:
				return fmt.Errorf("no scenario %q in %s", args[1], args[0])
			case found.Config == nil:
				return fmt.Errorf("scenario %q in %s carries no config: reports written before v0.5 cannot be promoted, rerun it", args[1], args[0])
			case found.Passed() && !found.FailsWithoutFaults && found.Verdict != VerdictBreached && !force:
				return fmt.Errorf("scenario %q passed in %s: there is nothing to keep as a regression test (--force promotes it anyway)", args[1], args[0])
			}
			sc := *found.Config
			if as != "" {
				sc.Name = as
			}
			sc.Meta = maps.Clone(sc.Meta)
			if sc.Meta == nil {
				sc.Meta = map[string]any{}
			}
			sc.Meta["promoted_from"] = fmt.Sprintf("%s#%s seed %d", filepath.Base(args[0]), found.Name, sc.Seed.Value)
			if err := promoteInto(into, sc); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added scenario %q (seed %d) to %s\n", sc.Name, sc.Seed.Value, into)
			return nil
		},
	}
	cmd.Flags().StringVar(&into, "into", "", "Arena config to add the scenario to")
	cmd.Flags().StringVar(&as, "as", "", "Name of the added scenario (default: its name in the report)")
	cmd.Flags().BoolVar(&force, "force", false, "Promote a scenario that passed")
	return cmd
}

func promoteInto(path string, sc ScenarioConfig) error {
	data, info, err := readConfigFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parsing %q: %w", path, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("%q is not an arena config: no top-level mapping", path)
	}
	seq := mappingValue(doc.Content[0], "scenarios")
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return fmt.Errorf("%q has no scenarios list to add to", path)
	}
	var cfg CIConfig
	if err := decodeStrict(&doc, data, &cfg); err != nil {
		return fmt.Errorf("invalid config %q: %w", path, err)
	}
	for _, existing := range cfg.Scenarios {
		if existing.Name == sc.Name {
			return fmt.Errorf("%q already has a scenario %q: pick another name with --as", path, sc.Name)
		}
	}
	var item yaml.Node
	if err := item.Encode(sc); err != nil {
		return fmt.Errorf("encoding scenario %q: %w", sc.Name, err)
	}
	seq.Content = append(seq.Content, &item)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return fmt.Errorf("encoding %q: %w", path, err)
	}
	_ = enc.Close()
	var out yaml.Node
	if err := yaml.Unmarshal(buf.Bytes(), &out); err != nil {
		return fmt.Errorf("re-reading the promoted config: %w", err)
	}
	var check CIConfig
	if err := decodeStrict(&out, buf.Bytes(), &check); err != nil {
		return fmt.Errorf("the promoted config would not load: %w", err)
	}
	added := check.Scenarios[len(check.Scenarios)-1]
	if err := validateScenario(len(check.Scenarios)-1, added); err != nil {
		return fmt.Errorf("the promoted scenario would not load: %w", err)
	}
	return writeConfigFile(path, buf.Bytes(), info.Mode().Perm())
}

func mappingValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func decodeStrict(doc *yaml.Node, data []byte, cfg *CIConfig) error {
	if err := checkKeys(doc, reflect.TypeFor[CIConfig](), ""); err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func readConfigFile(path string) (data []byte, info os.FileInfo, err error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, nil, fmt.Errorf("reading %q: %w", path, err)
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(filepath.Base(path))
	if err != nil {
		return nil, nil, fmt.Errorf("reading %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	info, err = f.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("reading %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%q is not a regular file", path)
	}
	data, err = io.ReadAll(io.LimitReader(f, maxConfig+1))
	if err != nil {
		return nil, nil, fmt.Errorf("reading %q: %w", path, err)
	}
	if len(data) > maxConfig {
		return nil, nil, fmt.Errorf("%q is larger than %d bytes", path, maxConfig)
	}
	return data, info, nil
}

func writeConfigFile(path string, data []byte, perm os.FileMode) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("writing %q: %w", path, err)
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(path)
	tmp := "." + name + ".promote"
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return fmt.Errorf("writing %q: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = root.Remove(tmp)
		return fmt.Errorf("writing %q: %w", path, err)
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmp)
		return fmt.Errorf("writing %q: %w", path, err)
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return fmt.Errorf("writing %q: %w", path, err)
	}
	return nil
}
