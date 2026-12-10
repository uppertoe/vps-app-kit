package main

import (
	"fmt"
	"io"
	"os"

	"github.com/uppertoe/vps-app-kit/register"
)

func intake(dir, sources, checkouts, snapshot string, deployed map[string]string, input, out string, n int, controls bool, stdin io.Reader, stdout, stderr io.Writer) int {
	if input != "" {
		f, err := os.Open(input)
		if err != nil {
			fmt.Fprintln(stderr, "kitregister:", err)
			return 2
		}
		defer f.Close()
		stdin = f
	}
	request, err := io.ReadAll(io.LimitReader(stdin, register.MaxRequestBytes+1))
	if err != nil {
		fmt.Fprintln(stderr, "kitregister: cannot read request:", err)
		return 2
	}
	cs, err := register.LoadSources(sources, dir, checkouts)
	snap, snapErr := register.LoadSnapshot(snapshot)
	var problems []string
	if err != nil {
		problems = append(problems, "The source catalogue or a selected manifest could not be read.")
	}
	if snapErr != nil {
		problems = append(problems, "The selected observation snapshot could not be read.")
	}
	result, err := register.DraftIntake(dir, out, request, cs, snap, deployed, n, controls, problems)
	if err != nil {
		fmt.Fprintln(stderr, "kitregister:", err)
		return 2
	}
	fmt.Fprintln(stdout, "Draft:", result.Path)
	for i, hit := range result.Hits {
		fmt.Fprint(stdout, register.FormatHit(i+1, hit.Doc))
		if hit.Doc.Status == nil {
			fmt.Fprintln(stdout, "   implementation release: unknown")
		}
	}
	if len(result.Hits) == 0 {
		fmt.Fprintln(stdout, "No matches in the searched sources. This does not establish absence.")
	}
	for _, problem := range result.Problems {
		fmt.Fprintln(stderr, "kitregister:", problem)
	}
	if len(result.Problems) != 0 {
		return 1
	}
	return 0
}
