// Command benchmarks measures how fast the Caja runtime is. It runs the
// programs next to it, and one that it makes to be large, from the root of the
// repository:
//
//	cargo build --release --manifest-path runtime/Cargo.toml
//	go run ./benchmarks -save before.json
//	go run ./benchmarks -compare before.json
//	go run ./benchmarks -against another/caja-rt
//	go run ./benchmarks -server
//
// The time is what the processor spent on the fastest of several runs, which
// other programs on the machine disturb least. A change of a few percent can
// still be chance. To be sure, use -against: it runs both runtimes by turns.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"caja-cli/internal/file"
	"caja-cli/internal/pipeline/il"
	"caja-cli/internal/script"
)

// functions is how many the large program has.
const functions = 3000

type benchmark struct{ name, path string }

func main() {
	rt := flag.String("rt", "runtime/target/release/caja-rt", "The runtime to measure")
	against := flag.String("against", "", "Another runtime to compare it with")
	compare := flag.String("compare", "", "A file from -save to compare it with")
	save := flag.String("save", "", "Where to save the times")
	runs := flag.Int("runs", 15, "How often to run each program")
	only := flag.String("only", "", "Only run programs with this in their name")
	server := flag.Bool("server", false, "Measure a server with different numbers of threads instead")
	flag.Parse()
	if err := run(*rt, *against, *compare, *save, *only, *runs, *server); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(rt, against, compare, save, only string, runs int, server bool) error {
	folder, err := os.MkdirTemp("", "caja-benchmarks")
	if err != nil {
		return err
	}
	defer os.RemoveAll(folder)
	if server {
		return measureServer(rt, folder)
	}
	benchmarks, err := prepare(folder)
	if err != nil {
		return err
	}
	before := map[string]float64{}
	if compare != "" {
		text, err := os.ReadFile(compare)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(text, &before); err != nil {
			return fmt.Errorf("%s: %w", compare, err)
		}
	}
	times := map[string]float64{}
	sum, count := 0.0, 0
	for _, b := range benchmarks {
		if !strings.Contains(b.name, only) {
			continue
		}
		now, old := math.Inf(1), math.Inf(1)
		var output, oldOutput string
		for range runs {
			if against != "" {
				if oldOutput, err = measure(against, b.path, &old); err != nil {
					return err
				}
			}
			if output, err = measure(rt, b.path, &now); err != nil {
				return err
			}
		}
		if against != "" {
			if output != oldOutput {
				return fmt.Errorf("%s: the runtimes print different things:\n%s%s", b.name, oldOutput, output)
			}
			before[b.name] = old
		}
		times[b.name] = now
		fmt.Printf("%-14s %8.1f ms", b.name, now)
		if old, ok := before[b.name]; ok {
			fmt.Printf("  before %8.1f ms  %+6.1f%%", old, (now/old-1)*100)
			sum += math.Log(now / old)
			count++
		}
		fmt.Println()
	}
	if count > 0 {
		fmt.Printf("%-14s %33s  %+6.1f%%\n", "all", "", (math.Exp(sum/float64(count))-1)*100)
	}
	if save == "" {
		return nil
	}
	text, err := json.MarshalIndent(times, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(save, append(text, '\n'), 0644)
}

// prepare writes the IL of each program to the folder.
func prepare(folder string) ([]benchmark, error) {
	paths, err := filepath.Glob(filepath.Join("benchmarks", "*"+file.EXTENSION))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no programs found; run this from the root of the repository")
	}
	large := filepath.Join(folder, "loading"+file.EXTENSION)
	if err := os.WriteFile(large, []byte(largeProgram()), 0644); err != nil {
		return nil, err
	}
	var benchmarks []benchmark
	for _, path := range slices.Concat(paths, []string{large}) {
		compiled, err := compile(path, folder)
		if err != nil {
			return nil, err
		}
		benchmarks = append(benchmarks, compiled)
	}
	return benchmarks, nil
}

// compile writes the IL of a program to the folder.
func compile(path, folder string) (benchmark, error) {
	source, err := os.ReadFile(path)
	if err != nil {
		return benchmark{}, err
	}
	program, _, analyzed, err := script.ParseWithDir(string(source), filepath.Dir(path), path)
	if err != nil {
		return benchmark{}, fmt.Errorf("%s: %w", path, err)
	}
	module, err := il.Generate(program, analyzed)
	if err != nil {
		return benchmark{}, fmt.Errorf("%s: %w", path, err)
	}
	name := strings.TrimSuffix(filepath.Base(path), file.EXTENSION)
	target := filepath.Join(folder, name+file.IL_EXTENSION)
	if err := os.WriteFile(target, []byte(module.String()), 0644); err != nil {
		return benchmark{}, err
	}
	return benchmark{strings.ReplaceAll(name, "_", " "), target}, nil
}

// largeProgram has many functions and uses one of them, so that nearly all of
// its time goes into reading and checking it.
func largeProgram() string {
	var source strings.Builder
	source.WriteString("import \"log\"\n")
	for i := range functions {
		fmt.Fprintf(&source, `let price%d = fn(age: Number, total: Number) -> Number {
	if (age >= 65 and total > %d) { return total * 0.2 }
	let text = "${age} and ${total}"
	if (text == "none") { return 0 }
	return total - %d
}
`, i, i, i)
	}
	source.WriteString("log.info(\"loading\", price7(70, 150))\n")
	return source.String()
}

// measure runs a program, keeps the lowest time in milliseconds, and returns
// what the program prints.
func measure(rt, path string, lowest *float64) (string, error) {
	command := exec.Command(rt, path)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("%s with %s: %w\n%s", path, rt, err, &stderr)
	}
	state := command.ProcessState
	spent := float64(state.UserTime()+state.SystemTime()) / float64(time.Millisecond)
	*lowest = min(*lowest, spent)
	return stdout.String(), nil
}
