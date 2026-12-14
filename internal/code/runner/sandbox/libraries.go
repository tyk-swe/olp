package sandbox

import (
	"debug/elf"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
)

func libraries(programs []string) ([]string, error) {
	dirs, err := filepath.Glob("/lib/*-linux-gnu")
	if err != nil {
		return nil, err
	}
	paths := append(dirs, "/lib64", "/lib", "/usr/lib64", "/usr/lib")
	found := make(map[string]string)
	for queue := slices.Clone(programs); len(queue) > 0; {
		current := queue[0]
		queue = queue[1:]
		binary, err := elf.Open(current)
		if err != nil {
			return nil, err
		}
		names, err := binary.ImportedLibraries()
		_ = binary.Close()
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			if found[name] != "" {
				continue
			}
			source, err := library(paths, name)
			if err != nil {
				return nil, err
			}
			found[name] = source
			queue = append(queue, source)
		}
	}
	var args []string
	loader := map[string]string{"amd64": "/lib64/ld-linux-x86-64.so.2", "arm64": "/lib/ld-linux-aarch64.so.1"}[runtime.GOARCH]
	pathsFound := slices.Collect(maps.Values(found))
	slices.Sort(pathsFound)
	for _, source := range pathsFound {
		args = append(args, "--ro-bind", source, source)
		if filepath.Base(loader) == filepath.Base(source) && source != loader {
			args = append(args, "--symlink", source, loader)
		}
	}
	return args, nil
}

func library(dirs []string, name string) (string, error) {
	if filepath.Base(name) == name && name != "." && name != ".." {
		for _, dir := range dirs {
			file := filepath.Join(dir, name)
			if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() {
				return file, nil
			}
		}
	}
	return "", fmt.Errorf("missing system library %q", name)
}
