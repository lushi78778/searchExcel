// licensebundle 从待交付的 Go 二进制及模块缓存生成许可材料。
package main

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
)

type moduleSource struct {
	Path, Version, Dir string
	Replace            *moduleSource
}

type component struct {
	Module  string        `json:"module"`
	Version string        `json:"version"`
	Replace *debug.Module `json:"replacement,omitempty"`
	Files   []string      `json:"files"`
}

func main() {
	binary := flag.String("binary", "", "待交付二进制的路径")
	output := flag.String("output", "", "程序包的 licenses 目录")
	goTool := flag.String("go", "go", "构建该二进制所用的 Go 命令")
	flag.Parse()
	if *binary == "" || *output == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := bundle(*goTool, *binary, *output); err != nil {
		log.Fatal(err)
	}
}

func bundle(goTool, binary, output string) error {
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		return err
	}
	root, err := exec.Command(goTool, "env", "GOROOT").Output()
	if err != nil {
		return fmt.Errorf("读取 Go 工具链路径：%w", err)
	}
	goFiles, err := copyNotices(strings.TrimSpace(string(root)), output, "go")
	if err != nil {
		return err
	}
	if !slices.Contains(goFiles, "go/LICENSE") {
		return errors.New("Go 工具链缺少 LICENSE")
	}
	components := []component{{Module: "Go", Version: info.GoVersion, Files: goFiles}}
	if len(info.Deps) > 0 {
		deps, err := collectModules(goTool, info, output)
		if err != nil {
			return err
		}
		components = append(components, deps...)
	}
	payload, err := json.MarshalIndent(components, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(output, "THIRD_PARTY.json"), append(payload, '\n'), 0644)
}

func collectModules(goTool string, info *debug.BuildInfo, output string) ([]component, error) {
	linked := make(map[string]*debug.Module, len(info.Deps))
	for _, dep := range info.Deps {
		linked[dep.Path] = dep
	}
	// 以交付程序记录的目标平台读取包目录，仅收集实际链接的模块。
	cmd := exec.Command(goTool, "list", "-deps", "-json", info.Path)
	cmd.Env = cmd.Environ()
	for _, setting := range info.Settings {
		switch setting.Key {
		case "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED":
			cmd.Env = append(cmd.Env, setting.Key+"="+setting.Value)
		}
	}
	cmd.Stderr = os.Stderr
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("读取构建依赖：%w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dirs := make(map[string]map[string]string, len(linked))
	for {
		var pkg struct {
			Dir    string
			Module *moduleSource
		}
		if err := dec.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if pkg.Module == nil || linked[pkg.Module.Path] == nil {
			continue
		}
		dep := linked[pkg.Module.Path]
		source, expected := pkg.Module, dep
		if source.Replace != nil && dep.Replace != nil {
			source, expected = source.Replace, dep.Replace
		}
		if source.Path != expected.Path || source.Version != expected.Version || (pkg.Module.Replace == nil) != (dep.Replace == nil) {
			return nil, fmt.Errorf("许可源码版本与二进制不符：%s", dep.Path)
		}
		if dirs[dep.Path] == nil {
			dirs[dep.Path] = make(map[string]string)
		}
		for dir := pkg.Dir; ; dir = filepath.Dir(dir) {
			rel, err := filepath.Rel(source.Dir, dir)
			if err != nil || !filepath.IsLocal(rel) || source.Dir == "" || dir == filepath.Dir(dir) {
				return nil, fmt.Errorf("依赖目录超出源码范围：%s", dep.Path)
			}
			dirs[dep.Path][rel] = dir
			if rel == "." {
				break
			}
		}
	}
	components := make([]component, 0, len(info.Deps))
	for _, dep := range info.Deps {
		entry := component{Module: dep.Path, Version: dep.Version, Replace: dep.Replace}
		for rel, dir := range dirs[dep.Path] {
			destination := filepath.Join("dependencies", filepath.FromSlash(dep.Path), rel)
			files, err := copyNotices(dir, output, destination)
			if err != nil {
				return nil, err
			}
			entry.Files = append(entry.Files, files...)
		}
		if !slices.ContainsFunc(entry.Files, func(name string) bool {
			base := noticeBase(filepath.Base(name))
			return base == "LICENSE" || base == "LICENCE" || base == "COPYING"
		}) {
			return nil, fmt.Errorf("二进制依赖缺少许可文件：%s@%s", dep.Path, dep.Version)
		}
		slices.Sort(entry.Files)
		components = append(components, entry)
	}
	slices.SortFunc(components, func(a, b component) int { return strings.Compare(a.Module, b.Module) })
	return components, nil
}

func noticeBase(name string) string {
	upper := strings.ToUpper(name)
	if suffix := strings.IndexAny(upper, ".-"); suffix >= 0 {
		return upper[:suffix]
	}
	return upper
}

func copyNotices(source, output, relative string) ([]string, error) {
	entries, err := os.ReadDir(source)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		base := noticeBase(entry.Name())
		switch base {
		case "LICENSE", "LICENCE", "COPYING", "COPYRIGHT", "NOTICE", "PATENTS", "THIRD_PARTY_NOTICES":
		default:
			continue
		}
		// 许可正文与同名 Go 声明分开，保留文本材料的原始字节。
		if strings.EqualFold(filepath.Ext(entry.Name()), ".go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			return nil, err
		}
		rel := filepath.Join(relative, entry.Name())
		dest := filepath.Join(output, rel)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(dest, data, 0644); err != nil {
			return nil, err
		}
		files = append(files, filepath.ToSlash(rel))
	}
	return files, nil
}
