package provider

func RegisterBuiltins(r *Registry) {
	for _, m := range []Module{openaiModule, anthropicModule, googleModule, deepseekModule{}, vercelModule{}, zcodeModule{}, minimaxModule{}, kimiModule{}, xiaomiModule{}, opencodeModule{}, zenmuxModule{}, commandcodeModule{}, typesafeModule} {
		if err := r.RegisterModule(m); err != nil {
			panic(err)
		}
	}
}
