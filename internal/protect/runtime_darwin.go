package protect

import (
	"github.com/ai-ecoverse/slicc-browsers/engine"
	"github.com/tetratelabs/wazero"
)

func engineConfig(extra []string) engine.Config {
	return engine.Config{ExtraOrigins: extra, RuntimeConfig: wazero.NewRuntimeConfigInterpreter()}
}

var sharedEngine = engine.New(engineConfig(nil))

func defaultClassifier() *engine.Engine { return sharedEngine }
