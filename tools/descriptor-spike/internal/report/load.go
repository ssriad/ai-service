// Package report handles corpus loading and result rendering.
package report

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"descriptorspike/internal/descriptor"
	"descriptorspike/internal/goals"
)

type descriptorFile struct {
	Domain      string                  `yaml:"domain"`
	Descriptors []descriptor.Descriptor `yaml:"descriptors"`
}

type goalFile struct {
	Domain   string       `yaml:"domain"`
	Requests []goals.Goal `yaml:"requests"`
}

type labelFile struct {
	Domain string        `yaml:"domain"`
	Labels []goals.Label `yaml:"labels"`
}

// LoadDomain reads descriptors.yaml, goals.yaml and labels.yaml from a
// directory. Domain is taken from the files, and stamped onto every record so
// cross-domain confusion (M4) is measurable.
func LoadDomain(dir string) ([]descriptor.Descriptor, goals.Set, error) {
	var ds []descriptor.Descriptor
	var set goals.Set

	var df descriptorFile
	if err := readYAML(filepath.Join(dir, "descriptors.yaml"), &df); err != nil {
		return nil, set, err
	}
	for i := range df.Descriptors {
		df.Descriptors[i].Domain = df.Domain
	}
	ds = df.Descriptors

	var gf goalFile
	if err := readYAML(filepath.Join(dir, "goals.yaml"), &gf); err != nil {
		return nil, set, err
	}
	for i := range gf.Requests {
		gf.Requests[i].Domain = gf.Domain
	}

	var lf labelFile
	if err := readYAML(filepath.Join(dir, "labels.yaml"), &lf); err != nil {
		return nil, set, err
	}
	labels := make(map[string]goals.Label, len(lf.Labels))
	for _, l := range lf.Labels {
		labels[l.GoalID] = l
	}

	set = goals.Set{Domain: gf.Domain, Goals: gf.Requests, Labels: labels}
	return ds, set, nil
}

func readYAML(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if err := yaml.Unmarshal(b, v); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}
