package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"aimem/internal/mcp"
	"aimem/internal/wiring"
)

const wireUsage = `usage: aimem wire [DIR] [-p|--project ID] [--hub NAME] [--groups a,b] [--check]
       aimem wire -p ID [--hub NAME] --member ROLE:NAME:CLIENT:DIR [--member ...] [--check]
       aimem wire --members [--check]`

// wireCmd wires a directory as a project from the installed binary: the
// project part of install.ps1 and install.sh, which call it.
func wireCmd(args []string, w io.Writer) error {
	fs := flag.NewFlagSet("wire", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	project := projectFlag(fs, "pin this project id in .aimem.json")
	hub := fs.String("hub", "", "bind this named hub in .aimem.json")
	groups := fs.String("groups", "", "set the knowledge groups in .aimem.json (comma-separated; empty for none)")
	check := fs.Bool("check", false, "report what is wired and what is missing; write nothing")
	var member memberFlag
	fs.Var(&member, "member", "set up a member of the project on this machine, "+memberForm)
	members := fs.Bool("members", false, "wire the folder of every recorded member again")
	var dirs []string
	for {
		if err := fs.Parse(args); err != nil {
			return errors.New(wireUsage)
		}
		if fs.NArg() == 0 {
			break
		}
		dirs = append(dirs, fs.Arg(0))
		args = fs.Args()[1:]
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if len(member) > 0 || *members {
		return wireTeam(member, *members, dirs, given, memberOptions{project: *project, hub: *hub, check: *check}, w)
	}
	if len(dirs) > 1 {
		return errors.New(wireUsage)
	}
	dir := "."
	if len(dirs) == 1 {
		dir = dirs[0]
	}
	o := wiring.ProjectOptions{Project: *project, Hub: *hub, Check: *check, StateRoot: stateRoot()}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "groups" {
			o.Groups = []string{}
			for _, g := range strings.Split(*groups, ",") {
				if g = strings.TrimSpace(g); g != "" {
					o.Groups = append(o.Groups, g)
				}
			}
		}
	})
	o.Home, _ = os.UserHomeDir()
	findings, err := wiring.Wire(dir, o)
	if err != nil {
		return err
	}
	failed, missing := false, false
	for _, f := range findings {
		detail := f.Detail
		if f.Repaired {
			detail = "written: " + detail
		}
		fmt.Fprintf(w, "  %-5s %s: %s\n", f.Level, f.File, detail)
		if f.Fix != "" {
			fmt.Fprintf(w, "        fix: %s\n", f.Fix)
		}
		failed = failed || f.Level == "fail"
		missing = missing || strings.Contains(f.Fix, "aimem wire")
	}
	// Read, never set: only joining a team turns the setting on.
	fmt.Fprintf(w, "  %-5s teams: %s\n", "info", mcp.TeamsSetting(dir, stateRoot()))
	switch {
	case failed:
		return errors.New("the project is not fully wired; see the failures above")
	case *check && missing:
		return errors.New("the project is not fully wired; run `aimem wire` here")
	case *check:
		fmt.Fprintln(w, "project wired")
	default:
		fmt.Fprintln(w, wiring.WiredLine())
	}
	return nil
}

// wireTeam is the two forms of wire for a project's members on this
// machine (wire_member.go). An option of the other forms is refused, never
// ignored.
func wireTeam(member memberFlag, members bool, dirs []string, given map[string]bool, o memberOptions, w io.Writer) error {
	// First: the options such a value took with it would be missed below.
	for _, v := range member {
		if err := swallowed(v); err != nil {
			return err
		}
	}
	switch {
	case members && len(member) > 0:
		return errors.New("--members wires the members that are recorded, --member sets one up: give one of the two")
	case members && len(dirs) > 0:
		return fmt.Errorf("--members takes the folders from the member records, so it takes no directory: %s", shown(dirs[0]))
	case members && (given["project"] || given["p"] || given["hub"] || given["groups"]):
		return errors.New("--members takes the project, the hub and the groups from each folder's .aimem.json: leave out --project, --hub and --groups")
	case len(dirs) > 0:
		return fmt.Errorf("with --member each member brings its own folder, so a separate directory is refused: %s. A DIR with a space is put in quotation marks with the whole value", shown(dirs[0]))
	case given["groups"]:
		return errors.New("--groups does not go with --member: set the groups with `aimem wire --groups` in the folder")
	}
	env, err := newMemberEnv(w)
	if err != nil {
		return err
	}
	if members {
		return wireMembers(o.check, env)
	}
	return runWireMember(member, o, env)
}

// runWireMember is wireMember; the shells' test prints what arrived instead.
var runWireMember = wireMember
