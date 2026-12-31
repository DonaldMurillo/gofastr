package framework

import (
	"context"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// RegisterProcessModule validates desc, registers it with the process-module
// supervisor and the module manager, and mounts its routes behind the module
// route gate. The module starts disabled. It panics on an invalid descriptor, a
// missing DB, a refused sandbox or a call after InitPlugins.
func (a *App) RegisterProcessModule(desc ProcessModuleDescriptor, approved ApprovedGrants) *App {
	if a.noModules {
		panic("framework: RegisterProcessModule requires modules; remove WithoutModules")
	}
	if a.initialized.Load() {
		panic(fmt.Sprintf("framework: RegisterProcessModule(%q) called after InitPlugins; register before App.Start", desc.Name))
	}
	sup := a.ensureProcessModuleSupervisor()
	if desc.TrustTier == TrustUntrusted {
		a.installSandboxFor(desc, approved)
	}
	reg, err := sup.Register(context.Background(), desc, approved)
	if err != nil {
		panic(fmt.Sprintf("framework: RegisterProcessModule(%q): %v", desc.Name, err))
	}
	if reg.Outcome == InstallGrantsChanged {
		a.Logger().Warn("process module grants changed; disabled until an operator re-enables it",
			"module", desc.Name, "previous_grants", grantsAsStrings(reg.PreviousGrants), "grants", grantsAsStrings(reg.EffectiveGrants))
	}
	a.modules.register(desc.Name, ModuleManifest{
		Version: desc.Version, Description: "process module: " + desc.Name, MigrationGroup: desc.MigrationGroup,
	})
	for _, route := range desc.Routes {
		a.modules.setCurrent(desc.Name)
		a.router.Handle(route.Method, route.Path, sup.ProxyHandler(desc.Name, route.ID))
		a.modules.clearCurrent()
	}
	a.modules.markProcess(desc.Name)
	return a
}

func (a *App) ensureProcessModuleSupervisor() *ProcessModuleSupervisor {
	if sup := a.ProcessModules(); sup != nil {
		return sup
	}
	if a.DB == nil {
		panic("framework: RegisterProcessModule requires WithDB: the ProcessModuleStore is SQL-backed (design §8)")
	}
	store, err := NewSQLProcessModuleStore(a.DB)
	if err != nil {
		panic(fmt.Sprintf("framework: RegisterProcessModule: %v", err))
	}
	if err := store.EnsureSchema(context.Background()); err != nil {
		panic(fmt.Sprintf("framework: RegisterProcessModule ensure schema: %v", err))
	}
	broker := NewBroker(a.router, a.registryView(), a.Events(), a.apiPrefix())
	tools := NewModuleToolRegistry(a.MCP, nil)
	sup, err := NewProcessModuleSupervisor(SupervisorConfig{
		Store: store, Broker: broker, ToolRegistrar: tools,
		Logf: func(format string, args ...any) {
			a.Logger().Warn(textsafe.ScrubControlBytes(fmt.Sprintf(format, args...)))
		},
	})
	if err != nil {
		panic(fmt.Sprintf("framework: RegisterProcessModule supervisor: %v", err))
	}
	tools.sup, a.processModules, a.moduleTools = sup, sup, tools
	inProcessToolGate := a.modules.toolAllowed
	a.MCP.SetCallGate(func(toolName string) error {
		if mod, ok := tools.ModuleFor(toolName); ok {
			return tools.GateForModule(mod)
		}
		return inProcessToolGate(toolName)
	})
	a.modules.SetProcessCoordinator(processCoordinatorAdapter{sup: sup})
	return sup
}

func (a *App) installSandboxFor(desc ProcessModuleDescriptor, approved ApprovedGrants) {
	if _, err := ValidateProcessModuleDescriptor(desc, approved); err != nil {
		panic(fmt.Sprintf("framework: RegisterProcessModule(%q): %v", desc.Name, err))
	}
	runner, err := a.ProcessModuleSandbox()
	if err != nil {
		panic(fmt.Sprintf("framework: RegisterProcessModule(%q): %v", desc.Name, &UntrustedNoSandboxError{Module: desc.Name, cause: err}))
	}
	a.ProcessModules().setSandbox(runner)
}

// ProcessModules returns the process-module supervisor, or nil when none is registered.
func (a *App) ProcessModules() *ProcessModuleSupervisor {
	sup, _ := a.processModules.(*ProcessModuleSupervisor)
	return sup
}

// NewModuleMigrationCoordinator returns a coordinator that applies a process
// module's migrations; it errors when no process module or DB is registered.
// SQLite refuses an untrusted module's migrations.
func (a *App) NewModuleMigrationCoordinator(opts ...CoordinatorOption) (*MigrationCoordinator, error) {
	sup := a.ProcessModules()
	if sup == nil {
		return nil, fmt.Errorf("framework: no process modules registered")
	}
	if a.DB == nil {
		return nil, fmt.Errorf("framework: migration coordinator requires WithDB")
	}
	c, err := NewMigrationCoordinator(sup.store, a.DB, opts...)
	if err != nil {
		return nil, err
	}
	c.afterApply = a.StatementCache().Reset
	return c, nil
}

type processCoordinatorAdapter struct{ sup *ProcessModuleSupervisor }

func (a processCoordinatorAdapter) Reconcile(name string) { a.sup.Reconcile(name) }

func (a processCoordinatorAdapter) DesiredEnabled(name string) bool {
	sl := a.sup.Slot(name)
	return sl != nil && sl.snapshot().enabled
}

func (a processCoordinatorAdapter) SetDesiredEnabled(ctx context.Context, name string, enabled bool) error {
	if enabled {
		return a.sup.Enable(ctx, name)
	}
	return a.sup.Disable(ctx, name)
}

func (a processCoordinatorAdapter) LocalInfo(name string) (ProcessModuleInfo, bool) {
	sl := a.sup.Slot(name)
	if sl == nil {
		return ProcessModuleInfo{}, false
	}
	return sl.info(), true
}
