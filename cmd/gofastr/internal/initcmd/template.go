package initcmd

import "errors"

// initTemplate names the starter `gofastr init --template` scaffolds.
type initTemplate string

const (
	templateFullstack initTemplate = "fullstack"
	templateUI        initTemplate = "ui"
	templateMinimal   initTemplate = "minimal"
	templateBarebones initTemplate = "barebones"
)

const templateChoices = "fullstack, ui, minimal, barebones (alias: core)"

func canonicalTemplate(name string) (initTemplate, bool) {
	switch name {
	case "fullstack", "ui", "minimal", "barebones":
		return initTemplate(name), true
	case "core":
		return templateBarebones, true
	}
	return "", false
}

func (t initTemplate) hasUI() bool                  { return t != templateBarebones }
func (t initTemplate) hasLayout() bool              { return t == templateFullstack || t == templateUI }
func (t initTemplate) hasFrameworkOnboarding() bool { return t != templateBarebones }
func (t initTemplate) hasEntities() bool            { return t == templateFullstack }

func checkTemplateFlags(o initOptions) error {
	if o.reinit {
		return checkReinitFlags(o)
	}
	if o.guardrails {
		return errors.New("--guardrails applies with --reinit only; new projects already include guardrails")
	}
	t := o.tmpl
	if o.noEntity && o.templateSet && t != templateMinimal {
		return errors.New("--no-entity is the same as --template=minimal; pass one starter, not both")
	}
	if o.noEntity {
		t = templateMinimal
	}
	if o.dbSet && t != templateFullstack {
		return errors.New("--db applies to --template=fullstack only; the " + string(t) + " template has no database")
	}
	return nil
}

// checkReinitFlags refuses the scaffold flags, which --reinit would ignore.
func checkReinitFlags(o initOptions) error {
	for _, f := range []struct {
		set  bool
		name string
	}{{o.templateSet, "--template"}, {o.noEntity, "--no-entity"}, {o.noGit, "--no-git"}, {o.dbSet, "--db"}, {o.modulePath != "", "--module"}} {
		if f.set {
			return errors.New(f.name + " picks what a new project scaffolds; --reinit refreshes only the onboarding files of an existing one")
		}
	}
	return nil
}
