package works

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"murilinho/internal/base"
)

// A specialist is a way of working: the phases of a kind of work, what closes
// each one and how to behave. It never grants a permission. The profile may
// replace or add specialists in especialistas/NAME.md, in the same format.
//
//go:embed assets/especialistas.md
var builtinSpecialists string

const (
	ProofText     = "texto"   // declared by the engine
	proofPlan     = "plano"   // closed by the plan tool
	proofReview   = "revisao" // an independent reviewer ran during the phase
	proofPR       = "pr"      // open or merged, with CI passing
	proofMerge    = "merge"   // merged, read by the controller
	proofOwner    = "dono"    // a later message from who asked
	Reviewer      = "revisor"
	Planner       = "planejador"
	specialistCap = 16000 // size of a definition
)

// The accesses that another person may have been given.
const (
	Read  = "leitura"
	Build = "implementar" // includes consulting
)

type phaseSpec struct{ Name, Title, Exit, Proof string }

type Specialist struct {
	Name, When, guide string
	Reads             bool   // never edits the files of a project
	Delegated         string // the access another person needs, or "" for the owner alone
	Phases            []phaseSpec
}

var specialistName = regexp.MustCompile(`^[a-zà-ú][a-zà-ú0-9-]{1,29}$`)
var phaseName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,29}$`)

func parseSpecialists(text string) ([]Specialist, error) {
	var out []Specialist
	var guide []string
	flush := func() error {
		if len(out) == 0 {
			return nil
		}
		s := &out[len(out)-1]
		s.guide = strings.TrimSpace(strings.Join(guide, "\n"))
		guide = nil
		if s.When == "" || len(s.Phases) == 0 || len(s.Phases) > 10 {
			return fmt.Errorf("especialista %s: faltam quando ou fases, ou há mais de 10 fases", s.Name)
		}
		return nil
	}
	for _, line := range strings.Split(text, "\n") {
		if name, ok := strings.CutPrefix(line, "# "); ok {
			if err := flush(); err != nil {
				return nil, err
			}
			name = strings.ToLower(strings.TrimSpace(name))
			if !specialistName.MatchString(name) || base.In(name, "status", "nenhum", "encerrar") {
				return nil, fmt.Errorf("nome de especialista inválido: %s", name)
			}
			// Without a word about access, the safest reading applies.
			out = append(out, Specialist{Name: name, Reads: true})
			continue
		}
		if len(out) == 0 {
			if strings.TrimSpace(line) != "" {
				return nil, fmt.Errorf("a definição começa com # NOME")
			}
			continue
		}
		s := &out[len(out)-1]
		if len(guide) > 0 {
			guide = append(guide, line)
			continue
		}
		if item, ok := strings.CutPrefix(line, "- "); ok {
			f := strings.Split(item, "|")
			for i := range f {
				f[i] = strings.TrimSpace(f[i])
			}
			if len(f) != 4 || !phaseName.MatchString(f[0]) || f[1] == "" || f[2] == "" || !base.In(f[3], ProofText, proofPlan, proofReview, proofPR, proofMerge, proofOwner) {
				return nil, fmt.Errorf("especialista %s: fase inválida: %s", s.Name, item)
			}
			for _, p := range s.Phases {
				if p.Name == f[0] {
					return nil, fmt.Errorf("especialista %s: fase repetida: %s", s.Name, f[0])
				}
			}
			s.Phases = append(s.Phases, phaseSpec{f[0], f[1], f[2], f[3]})
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		value = strings.TrimSpace(value)
		switch {
		case ok && key == "quando":
			s.When = value
		case ok && key == "acesso" && base.In(value, "escrita", "leitura"):
			s.Reads = value == "leitura"
		case ok && key == "delegado" && base.In(value, Read, Build, "não"):
			s.Delegated = strings.TrimSuffix(value, "não")
		case strings.TrimSpace(line) == "":
			if len(s.Phases) > 0 {
				guide = append(guide, line)
			}
		default:
			return nil, fmt.Errorf("especialista %s: linha não reconhecida: %s", s.Name, line)
		}
	}
	return out, flush()
}

// Catalog returns the built-in ones with those of the profile on top, and
// what was wrong with any file left out.
func Catalog(root string) (out []Specialist, problems []string) {
	out, err := parseSpecialists(builtinSpecialists)
	if err != nil {
		return nil, []string{err.Error()}
	}
	files, _ := filepath.Glob(filepath.Join(root, "especialistas", "*.md"))
	sort.Strings(files)
	for _, path := range files {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > specialistCap {
			problems = append(problems, filepath.Base(path)+": não é um arquivo comum ou é grande demais")
			continue
		}
		b, err := os.ReadFile(path)
		var own []Specialist
		if err == nil {
			own, err = parseSpecialists(string(b))
		}
		if err != nil {
			problems = append(problems, filepath.Base(path)+": "+err.Error())
			continue
		}
		for _, s := range own {
			found := false
			for i := range out {
				if out[i].Name == s.Name {
					out[i], found = s, true
				}
			}
			if !found {
				out = append(out, s)
			}
		}
	}
	return out, problems
}

// Find looks a specialist up by name.
func Find(root, name string) (Specialist, bool) {
	list, _ := Catalog(root)
	for _, s := range list {
		if s.Name == strings.ToLower(strings.TrimSpace(name)) {
			return s, true
		}
	}
	return Specialist{}, false
}

// allows says whether who asked may put this specialist to work.
func (s Specialist) allows(access string) bool {
	switch access {
	case "":
		return true // the owner
	case Build:
		return s.Delegated != ""
	}
	return s.Delegated == Read
}
