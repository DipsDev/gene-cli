package cmd

import (
	"fmt"
	"github.com/spf13/cobra"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/DipsDev/gene-cli/internal/compiler"
)

func init() {
	rootCmd.AddCommand(buildCmd)
}

var buildCmd = &cobra.Command{
	Use:   "build [path...]",
	Short: "Builds your gene files into compiled go files.",
	Long:  `Builds your gene files. The paths may be a absolute path to a file or a directory.`,
	Args:  cobra.MinimumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		err := build(args)
		if err != nil {
			slog.Error(err.Error())
			return
		}
	},
}

func build(patterns []string) error {
	files, err := findGeneFiles(patterns)
	if err != nil {
		return err
	}

	if len(files) == 0 {
		fmt.Println("no .gene files found")
		return nil
	}

	var failed int
	for _, src := range files {
		out := strings.TrimSuffix(src, ".gene") + "_generated.go"
		if err := compileFile(src, out); err != nil {
			fmt.Fprintf(os.Stderr, "✗  %s: %v\n", src, err)
			failed++
			continue
		}
		fmt.Printf("✓  %s → %s\n", src, out)
	}

	if failed > 0 {
		return fmt.Errorf("%d file(s) failed to compile", failed)
	}
	return nil
}

func compileFile(src, out string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}

	parser := compiler.NewParser(string(data))
	file, err := parser.ParseFile()
	if err != nil {
		return fmt.Errorf("compile: %w", err)
	}

	gen := compiler.NewCodeGen()
	output := gen.Generate(file)

	if err := os.WriteFile(out, []byte(output), 0644); err != nil {
		return fmt.Errorf("write: %w", err)
	}

	return nil
}

func findGeneFiles(patterns []string) ([]string, error) {
	var files []string

	for _, pattern := range patterns {
		// "./..." → walk the whole tree from "."
		root := strings.TrimSuffix(pattern, "/...")
		recursive := strings.HasSuffix(pattern, "/...") || pattern == "./..."

		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				// skip hidden dirs (e.g. .git) unless it's the root
				if path != root && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				// if not recursive, skip subdirectories
				if !recursive && path != root {
					return filepath.SkipDir
				}
				return nil
			}
			if filepath.Ext(path) == ".gene" {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walking %s: %w", pattern, err)
		}
	}

	return files, nil
}
