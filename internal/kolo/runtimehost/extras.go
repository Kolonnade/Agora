package runtimehost

import (
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/runner/runtime"
)

// applySpecExtras copies the LiveSpec fields that only some adapters use.
func applySpecExtras(spec *runtime.Spec, ls *runner.LiveSpec) {
	spec.OpenCodePlugins = ls.OpenCodePlugins
}
