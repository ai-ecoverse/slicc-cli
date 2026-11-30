//go:build !darwin

package protect

import "github.com/ai-ecoverse/slicc-browsers/engine"

func engineConfig(extra []string) engine.Config { return engine.Config{ExtraOrigins: extra} }

func defaultClassifier() *engine.Engine { return engine.Default() }
