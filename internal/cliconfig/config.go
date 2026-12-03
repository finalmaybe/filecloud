// Package cliconfig applies optional file configuration to a command's flags.
package cliconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"go.yaml.in/yaml/v3"
)

const (
	configFlag     = "config"
	configSuffixes = ".yaml, .yml, .toml, .json"
)

var ErrConfig = errors.New("invalid CLI configuration")

type FlagSet struct {
	*flag.FlagSet
	path       string
	pathCount  int
	envPaths   map[string]**string
	repeatable map[string]bool
}

func NewFlagSet(command string, output io.Writer) *FlagSet {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(output)
	set := &FlagSet{FlagSet: flags}
	flags.Func(configFlag, "Read command options from a `file` (supported final suffixes: "+configSuffixes+"; case-insensitive)", func(path string) error {
		set.pathCount++
		set.path = path
		return nil
	})
	return set
}

// EnvPath allows an existing environment-backed path to be overridden by config.
// The destination remains nil when absent and points to an empty string when explicitly cleared.
func (f *FlagSet) EnvPath(name string, destination **string) {
	if f.envPaths == nil {
		f.envPaths = make(map[string]**string)
	}
	f.envPaths[name] = destination
}

// Repeatable registers a repeatable string flag which can also take a config array.
func (f *FlagSet) Repeatable(name, usage string, set func(string) error) {
	if f.repeatable == nil {
		f.repeatable = make(map[string]bool)
	}
	f.repeatable[name] = true
	f.Func(name, usage, set)
}

// SplitLeading extracts config options before a command name without inspecting its flag values.
func SplitLeading(args []string) (prefix, remaining []string, err error) {
	for len(args) > 0 {
		name, _, hasValue := strings.Cut(args[0], "=")
		if name != "--"+configFlag && name != "-"+configFlag {
			break
		}
		n := 1
		if !hasValue {
			if len(args) < 2 {
				return nil, nil, fmt.Errorf("%w: --config requires a file", ErrConfig)
			}
			n++
		}
		prefix = append(prefix, args[:n]...)
		args = args[n:]
	}
	return prefix, args, nil
}

func (f *FlagSet) Parse(args []string) error {
	if err := f.FlagSet.Parse(args); err != nil || f.pathCount == 0 {
		return err
	}
	if f.pathCount > 1 {
		return fmt.Errorf("%w: specify --config only once", ErrConfig)
	}
	values, err := f.load()
	if err != nil {
		return err
	}
	explicit := make(map[string]bool)
	f.Visit(func(option *flag.Flag) { explicit[option.Name] = true })
	for _, name := range slices.Sorted(maps.Keys(values)) {
		if explicit[name] {
			continue
		}
		if err := f.apply(name, values[name]); err != nil {
			// Flag errors can quote their input. Only report a registered key.
			return fmt.Errorf("%w: invalid value for %s in %s", ErrConfig, name, f.Name())
		}
	}
	return nil
}

type options = map[string]any

func (f *FlagSet) load() (options, error) {
	var decode func([]byte) (options, error)
	switch strings.ToLower(filepath.Ext(f.path)) {
	case ".yaml", ".yml":
		decode = decodeYAMLConfig
	case ".toml":
		decode = decodeTOMLConfig
	case ".json":
		decode = decodeJSONConfig
	default:
		return nil, fmt.Errorf("%w: --config requires a file with a supported suffix (%s; case-insensitive)", ErrConfig, configSuffixes)
	}
	info, err := os.Stat(f.path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: --config must name a readable regular file", ErrConfig)
	}
	file, err := os.Open(f.path)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot open --config file", ErrConfig)
	}
	defer file.Close()
	const maxSize = 1 << 20
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil || len(data) > maxSize {
		return nil, fmt.Errorf("%w: cannot read --config file or it exceeds 1 MiB", ErrConfig)
	}
	root, err := decode(data)
	if err != nil {
		return nil, err
	}
	selected := make(options)
	for key := range root {
		if key != "defaults" && key != "commands" {
			return nil, fmt.Errorf("%w: expected only defaults and commands at the top level", ErrConfig)
		}
	}
	if section, present := root["defaults"]; present {
		defaults := defaultsObject(section)
		if defaults == nil {
			return nil, fmt.Errorf("%w: defaults must be an object", ErrConfig)
		}
		for name, value := range defaults {
			if f.supports(name) {
				selected[name] = value
			}
		}
	}
	if section, present := root["commands"]; present {
		commands := commandsObject(section)
		if commands == nil {
			return nil, fmt.Errorf("%w: commands must map command names to objects", ErrConfig)
		}
		for name, value := range commands[f.Name()] {
			if !f.supports(name) {
				return nil, fmt.Errorf("%w: unsupported key in commands[%q]; see command help and the configuration guide", ErrConfig, f.Name())
			}
			selected[name] = value
		}
	}
	return selected, nil
}

func decodeJSONConfig(data []byte) (options, error) {
	var sections map[string]json.RawMessage
	if err := json.Unmarshal(data, &sections); err != nil || sections == nil {
		return nil, invalidConfigObject("JSON")
	}
	root := make(options, len(sections))
	for key, section := range sections {
		root[key] = section
	}
	return root, nil
}

func decodeTOMLConfig(data []byte) (options, error) {
	var root options
	if err := toml.Unmarshal(data, &root); err != nil || root == nil {
		return nil, invalidConfigObject("TOML")
	}
	return root, nil
}

func decodeYAMLConfig(data []byte) (options, error) {
	var root any
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&root); err != nil {
		return nil, invalidConfigObject("YAML")
	}
	object, ok := root.(options)
	var extra yaml.Node
	if !ok || decoder.Decode(&extra) != io.EOF {
		return nil, invalidConfigObject("YAML")
	}
	return object, nil
}

func invalidConfigObject(format string) error {
	// Parser errors can quote configuration keys and values.
	return fmt.Errorf("%w: expected a %s object", ErrConfig, format)
}

func defaultsObject(section any) options {
	if raw, ok := section.(json.RawMessage); ok {
		var defaults options
		if decodeJSONOptions(raw, &defaults) != nil {
			return nil
		}
		return defaults
	}
	defaults, _ := section.(options)
	return defaults
}

func commandsObject(section any) map[string]options {
	var commands map[string]options
	if raw, ok := section.(json.RawMessage); ok {
		// As before, decoding into a map of objects rejects a non-object
		// command even if a later duplicate command is a valid object.
		if decodeJSONOptions(raw, &commands) != nil {
			return nil
		}
	} else {
		object, ok := section.(options)
		if !ok {
			return nil
		}
		commands = make(map[string]options, len(object))
		for name, command := range object {
			commands[name], _ = command.(options)
		}
	}
	for _, command := range commands {
		if command == nil {
			return nil
		}
	}
	return commands
}

func decodeJSONOptions(data json.RawMessage, destination any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(destination)
}

func (f *FlagSet) supports(name string) bool {
	return f.envPaths[name] != nil || (name != configFlag && f.Lookup(name) != nil)
}

func (f *FlagSet) apply(name string, value any) error {
	if destination := f.envPaths[name]; destination != nil {
		path, ok := value.(string)
		if !ok {
			return ErrConfig
		}
		*destination = &path
		return nil
	}
	if entries, ok := value.([]any); ok && f.repeatable[name] {
		for _, entry := range entries {
			if _, ok := entry.(string); !ok {
				return ErrConfig
			}
		}
		for _, entry := range entries {
			if err := f.Set(name, entry.(string)); err != nil {
				return err
			}
		}
		return nil
	}
	if value, ok := value.(string); ok {
		return f.Set(name, value)
	}
	if getter, ok := f.Lookup(name).Value.(flag.Getter); ok {
		switch getter.Get().(type) {
		case bool:
			if value, ok := value.(bool); ok {
				return f.Set(name, fmt.Sprint(value))
			}
		case int, int64:
			switch value := value.(type) {
			case int, int64, uint64, json.Number:
				return f.Set(name, fmt.Sprint(value))
			}
		}
	}
	return ErrConfig
}
