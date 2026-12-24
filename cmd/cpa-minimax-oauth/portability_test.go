package main

import (
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

// 日常 CI 只跑 Linux。此测试限制插件包保持平台无关，若未来确实需要引入
// 平台专属实现或系统调用，应同步评估是否补回对应平台的 CI 验证。
func TestPluginPortabilityGuards(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}

	platformSuffixes := map[string]bool{
		"aix": true, "android": true, "darwin": true, "dragonfly": true,
		"freebsd": true, "illumos": true, "ios": true, "js": true,
		"linux": true, "netbsd": true, "openbsd": true, "plan9": true,
		"solaris": true, "unix": true, "wasip1": true, "windows": true,
		"386": true, "amd64": true, "arm": true, "arm64": true,
		"loong64": true, "mips": true, "mips64": true, "mips64le": true,
		"mipsle": true, "ppc64": true, "ppc64le": true, "riscv64": true,
		"s390x": true, "wasm": true,
	}
	allowedABIHeaders := map[string]bool{
		"<stdint.h>": true,
		"<stdlib.h>": true,
	}

	fset := token.NewFileSet()
	checkedABIPreamble := false
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		name := entry.Name()
		stem := strings.TrimSuffix(strings.TrimSuffix(name, ".go"), "_test")
		if idx := strings.LastIndexByte(stem, '_'); idx >= 0 {
			if suffix := stem[idx+1:]; platformSuffixes[suffix] {
				t.Errorf("%s: platform-specific filename suffix _%s is disallowed", name, suffix)
			}
		}

		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		file, err := parser.ParseFile(fset, name, src, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}

		for _, cg := range file.Comments {
			if cg.Pos() >= file.Package {
				break
			}
			for _, c := range cg.List {
				if constraint.IsGoBuild(c.Text) || constraint.IsPlusBuild(c.Text) {
					t.Errorf("%s: build constraint %q is disallowed in plugin package", name, c.Text)
				}
			}
		}

		for _, decl := range file.Decls {
			genDecl, ok := decl.(*ast.GenDecl)
			if !ok || genDecl.Tok != token.IMPORT {
				continue
			}
			for _, spec := range genDecl.Specs {
				imp := spec.(*ast.ImportSpec)
				pkgPath, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					t.Fatalf("%s: unquote import %s: %v", name, imp.Path.Value, err)
				}
				if pkgPath == "syscall" || strings.HasPrefix(pkgPath, "golang.org/x/sys/") {
					t.Errorf("%s: platform-specific import %q is disallowed", name, pkgPath)
				}
				if pkgPath != "C" {
					continue
				}
				if name != "abi.go" {
					t.Errorf("%s: only abi.go may import \"C\" so pure-Go code stays cross-checkable", name)
					continue
				}
				doc := imp.Doc
				if doc == nil && !genDecl.Lparen.IsValid() {
					doc = genDecl.Doc
				}
				if doc == nil {
					t.Errorf("%s: missing C preamble comment before import \"C\"", name)
					continue
				}
				checkedABIPreamble = true
				for _, line := range strings.Split(doc.Text(), "\n") {
					trimmed := strings.TrimSpace(line)
					if !strings.HasPrefix(trimmed, "#") {
						continue
					}
					directive := strings.TrimSpace(strings.TrimPrefix(trimmed, "#"))
					if strings.HasPrefix(directive, "cgo") {
						t.Errorf("%s: #cgo directive %q is disallowed in portable ABI layer", name, trimmed)
					}
					if strings.HasPrefix(directive, "include") {
						header := strings.TrimSpace(strings.TrimPrefix(directive, "include"))
						if !allowedABIHeaders[header] {
							t.Errorf("%s: C header %q is not in portable whitelist", name, header)
						}
					}
				}
			}
		}
	}
	if !checkedABIPreamble {
		t.Error("did not inspect abi.go C preamble")
	}
}
