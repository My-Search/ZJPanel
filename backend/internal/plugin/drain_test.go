package plugin

import (
	"testing"
	sdk "zjpanel/backend/sdk/plugin"
)

type drainPlugin struct {
	lifecyclePlugin
	done chan struct{}
}

func (p *drainPlugin) BeginDrain(bool) (<-chan struct{}, bool) { return p.done, true }

func TestDisableBlocksNewGenerationUntilDrained(t *testing.T) {
	m, _ := newBadgeTestManager(t)
	defer m.StopAll()
	done := make(chan struct{})
	m.RegisterBuiltin(func() sdk.Plugin {
		return &drainPlugin{lifecyclePlugin: lifecyclePlugin{init: func(sdk.Context) error { return nil }}, done: done}
	})
	if err := m.Enable("fixture"); err != nil {
		t.Fatal(err)
	}
	if err := m.Disable("fixture"); err != nil {
		t.Fatal(err)
	}
	if !m.isDraining("fixture") || m.current("fixture") != nil || m.Enable("fixture") == nil {
		t.Fatal("旧任务未退出时允许重开")
	}
	close(done)
	if err := m.Enable("fixture"); err != nil {
		t.Fatal(err)
	}
}
