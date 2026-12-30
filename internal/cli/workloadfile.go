package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// workloadFile is one workload read from a .yaml or .yml file: its id and the spec to send.
type workloadFile struct {
	Path string
	ID   string
	Name string
	Spec map[string]any // every key but id, as written, after a round trip through JSON
}

// fileSchema lists the keys a workload file may hold; the strict decoder refuses any other.
// checkTypes knows only the kinds of field used here: a new kind needs a case there.
type fileSchema struct {
	ID          string         `yaml:"id"`
	Name        string         `yaml:"name"`
	MemoryMiB   *int           `yaml:"memory_mib"`
	VCPUs       *int           `yaml:"vcpus"`
	OSVariant   string         `yaml:"os_variant"`
	Firmware    string         `yaml:"firmware"`
	DiskKind    string         `yaml:"disk_kind"`
	DiskSizeGiB *int           `yaml:"disk_size_gib"`
	Pool        string         `yaml:"pool"`
	DiskPath    string         `yaml:"disk_path"`
	SourceKind  string         `yaml:"source_kind"`
	SourcePath  string         `yaml:"source_path"`
	Network     string         `yaml:"network"`
	VNC         *bool          `yaml:"vnc"`
	Serial      *bool          `yaml:"serial"`
	Tuning      map[string]any `yaml:"tuning"`
	Placement   *struct {
		Pinned       string         `yaml:"pinned"`
		Cluster      string         `yaml:"cluster"`
		HostSelector map[string]any `yaml:"host_selector"`
	} `yaml:"placement"`
	Lifecycle    string `yaml:"lifecycle"`
	Failover     string `yaml:"failover"`
	RestartGrace *int   `yaml:"restart_grace"`
	Power        string `yaml:"power"`
	Orphan       string `yaml:"orphan"`
	CloudInit    *struct {
		UserData      string `yaml:"user_data"`
		MetaData      string `yaml:"meta_data"`
		NetworkConfig string `yaml:"network_config"`
	} `yaml:"cloud_init"`
}

// notFoundIn turns the decoder's "field x not found in type struct {...}" into plain words.
var notFoundIn = regexp.MustCompile(` not found in type .*$`)

var workloadID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var fileEnums = []struct {
	key     string
	value   func(*fileSchema) string
	allowed []string
}{
	{"lifecycle", func(s *fileSchema) string { return s.Lifecycle }, []string{"create", "libvirt-autostart", "cluster"}},
	{"failover", func(s *fileSchema) string { return s.Failover }, []string{"none", "on_goodbye", "on_loss"}},
	{"power", func(s *fileSchema) string { return s.Power }, []string{"running", "stopped"}},
	{"orphan", func(s *fileSchema) string { return s.Orphan }, []string{"enforce", "strict"}},
}

// workloadSource is what -f names: the workload files and the manager they belong to.
type workloadSource struct {
	Files  []workloadFile
	GitOps string // the repo_id of the gitops.yaml in -f's directory or a parent, or ""
	Dir    bool   // -f named a directory: the files are the whole desired state
}

// loadWorkloads reads every workload file under path (a file or a directory, walked
// recursively) and checks them all. Any error stops the whole run: nothing is sent.
func loadWorkloads(path string) (*workloadSource, error) {
	// Resolve symlinks first: WalkDir does not follow a symlinked root, and the gitops.yaml
	// above the files must be looked for where they really are.
	if li, err := os.Lstat(path); err == nil && li.Mode()&fs.ModeSymlink != 0 {
		if ti, err := os.Stat(path); err == nil && !ti.IsDir() {
			return nil, fmt.Errorf("%s is a symlink: workload files must be regular files", path)
		}
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	root := path
	if !info.IsDir() {
		root = filepath.Dir(path)
	}
	src := &workloadSource{Dir: info.IsDir()}
	if src.GitOps, err = findGitOps(root); err != nil {
		return nil, err
	}
	var paths []string
	if info.IsDir() {
		err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// .git, .github and the like hold YAML that is not a workload.
			if d.IsDir() && p != path && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			// WalkDir does not follow a symlinked directory: its files would be skipped
			// silently, and a skipped file is a pruned workload. A link that cannot be
			// followed may stand for a directory too.
			if d.Type()&fs.ModeSymlink != 0 {
				info, err := os.Stat(p)
				if err != nil {
					return fmt.Errorf("symlink: %w", err)
				}
				if info.IsDir() {
					return fmt.Errorf("%s is a symlink to a directory: not followed", p)
				}
			}
			// The files next to it belong to that repository's manager, not to this run's.
			if dir := filepath.Dir(p); p != path && isGitOpsFile(p) && dir != path {
				return fmt.Errorf("%s marks a GitOps repository inside %s: run svmmctl diff -f %s on it", p, path, dir)
			}
			if !d.IsDir() && isWorkloadFile(p) && !isGitOpsFile(p) {
				if d.Type()&fs.ModeSymlink != 0 {
					return fmt.Errorf("%s is a symlink: workload files must be regular files", p)
				}
				paths = append(paths, p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	} else {
		paths = []string{path}
	}
	seen := map[string]string{}
	for _, p := range paths {
		w, err := readWorkloadFile(p)
		if err != nil {
			return nil, err
		}
		if other, dup := seen[w.ID]; dup {
			return nil, fmt.Errorf("%s and %s both hold workload %s", other, p, w.ID)
		}
		seen[w.ID] = p
		src.Files = append(src.Files, *w)
	}
	return src, nil
}

func isWorkloadFile(p string) bool {
	ext := strings.ToLower(filepath.Ext(p))
	return ext == ".yaml" || ext == ".yml"
}

func isGitOpsFile(p string) bool {
	b := filepath.Base(p)
	return b == "gitops.yaml" || b == "gitops.yml"
}

// findGitOps looks for a gitops.yaml in dir and then in its parents, up to the filesystem root
// or the first directory that holds .git, and returns its repo_id, or "" when there is none.
func findGitOps(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		repo, err := readGitOps(dir)
		if repo != "" || err != nil {
			return repo, err
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return "", nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", nil
		}
		dir = parent
	}
}

// readGitOps returns the repo_id of dir/gitops.yaml, or "" when there is no such file.
func readGitOps(dir string) (string, error) {
	for _, name := range []string{"gitops.yaml", "gitops.yml"} {
		p := filepath.Join(dir, name)
		b, err := readRegular(p)
		if errors.Is(err, fs.ErrNotExist) {
			if _, lerr := os.Lstat(p); lerr == nil {
				return "", fmt.Errorf("%s is a symlink to a file that does not exist", p)
			}
			continue
		}
		if err != nil {
			return "", err
		}
		var g struct {
			RepoID string `yaml:"repo_id"`
		}
		if err := decodeOne(b, &g, false); err != nil || g.RepoID == "" {
			return "", fmt.Errorf("%s: needs one YAML document with repo_id: NAME", p)
		}
		return g.RepoID, nil
	}
	return "", nil
}

// readRegular reads p, or the file it links to, only when it is a regular file: a FIFO would block.
func readRegular(p string) ([]byte, error) {
	info, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	return os.ReadFile(p)
}

func readWorkloadFile(p string) (*workloadFile, error) {
	b, err := readRegular(p)
	if err != nil {
		return nil, err
	}
	var s fileSchema
	if err := decodeOne(b, &s, true); err != nil {
		return nil, fmt.Errorf("%s: %v", p, err)
	}
	if err := checkSchema(&s); err != nil {
		return nil, fmt.Errorf("%s: %v", p, err)
	}
	var raw map[string]any
	if err := decodeOne(b, &raw, false); err != nil {
		return nil, fmt.Errorf("%s: %v", p, err)
	}
	if err := checkTypes("", raw, reflect.TypeFor[fileSchema]()); err != nil {
		return nil, fmt.Errorf("%s: %v", p, err)
	}
	delete(raw, "id")
	j, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: cannot be sent as JSON: %v", p, err)
	}
	spec := map[string]any{}
	if err := json.Unmarshal(j, &spec); err != nil {
		return nil, fmt.Errorf("%s: %v", p, err)
	}
	return &workloadFile{Path: p, ID: s.ID, Name: s.Name, Spec: spec}, nil
}

// decodeOne decodes the single YAML document in b; strict refuses keys v does not know.
func decodeOne(b []byte, v any, strict bool) error {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(strict)
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("empty file")
		}
		var te *yaml.TypeError
		if errors.As(err, &te) {
			for i, e := range te.Errors {
				te.Errors[i] = notFoundIn.ReplaceAllString(e, " is not an allowed key")
			}
		}
		return err
	}
	var more any
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return errors.New("holds more than one YAML document: one workload per file")
	}
	return nil
}

// checkTypes refuses a value the typed decode converted (123 to "123", yes to true, 2.5 to 2):
// the spec is sent as v has it, so what was checked would not be what is sent.
func checkTypes(key string, v any, t reflect.Type) error {
	switch v.(type) {
	case nil:
		return nil
	case time.Time: // sent as 2026-12-25T00:00:00Z, wherever it is
		return fmt.Errorf("%s is not text: put it in quotes", key)
	}
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		m, _ := v.(map[string]any)
		for i := range t.NumField() {
			f := t.Field(i)
			k := f.Tag.Get("yaml")
			if err := checkTypes(strings.TrimPrefix(key+"."+k, "."), m[k], f.Type); err != nil {
				return err
			}
		}
	case reflect.Map, reflect.Interface: // free-form: only dates are refused
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				if err := checkTypes(key+"."+k, e, t); err != nil {
					return err
				}
			}
		case []any:
			for i, e := range v {
				if err := checkTypes(fmt.Sprintf("%s.%d", key, i), e, t); err != nil {
					return err
				}
			}
		}
	case reflect.String:
		if _, ok := v.(string); !ok {
			return fmt.Errorf("%s is not text: put it in quotes", key)
		}
	case reflect.Bool:
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s is not true or false", key)
		}
	case reflect.Int:
		if f, ok := v.(float64); ok && f != math.Trunc(f) {
			return fmt.Errorf("%s is not a whole number", key)
		}
	}
	return nil
}

func checkSchema(s *fileSchema) error {
	switch {
	case s.ID == "":
		return errors.New("id is required")
	case !workloadID.MatchString(s.ID):
		return fmt.Errorf("id %q is not a lower-case uuid (8-4-4-4-12)", s.ID)
	case strings.TrimSpace(s.Name) == "":
		return errors.New("name is required")
	case s.Placement != nil && s.Placement.Pinned != "" && (s.Placement.Cluster != "" || s.Placement.HostSelector != nil):
		return errors.New("placement is either pinned or cluster with host_selector, not both")
	case s.RestartGrace != nil && *s.RestartGrace < 0:
		return errors.New("restart_grace must not be negative")
	}
	for _, e := range fileEnums {
		if v := e.value(s); v != "" && !slices.Contains(e.allowed, v) {
			return fmt.Errorf("%s %q is not one of %s", e.key, v, strings.Join(e.allowed, ", "))
		}
	}
	return nil
}
