package gateway

import (
	"slices"
	"testing"

	"github.com/lidessen/crabbro/internal/gateway/config"
	"github.com/lidessen/crabbro/internal/secret"
)

func TestRouteAndPlanModelFamiliesBroadcast(t *testing.T) {
	gw, err := New(Options{RootDir: t.TempDir()}, secret.New(t.TempDir()), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gw.Stop() }()

	snap := gw.Config.Snapshot()
	p1 := &config.Plan{
		ID: "p1",
		Models: map[string]*config.ModelSpec{
			"glm-a":    {ModelFamily: "glm"},
			"openai-a": {ModelFamily: "openai"},
			"unknown":  {},
		},
	}
	p2 := &config.Plan{
		ID: "p2",
		Models: map[string]*config.ModelSpec{
			"anth-a":   {ModelFamily: "anthropic"},
			"openai-b": {ModelFamily: "openai"},
		},
	}
	rt := &config.Route{
		ID:     "fam-route",
		Family: config.FamilyGenerative,
		Targets: []config.Target{
			{Plan: "p1", Model: "openai-a"},
			{Plan: "p1", Model: "glm-a"},
			{Plan: "p2", Model: "anth-a"},
			{Plan: "p2", Model: "openai-b"},
			{Plan: "p1", Model: "unknown"},
		},
	}
	snap.Plans = map[string]*config.Plan{"p1": p1, "p2": p2}
	snap.AllPlans = map[string]*config.Plan{"p1": p1, "p2": p2}
	snap.Routes = []*config.Route{rt}
	snap.AllRoutes = []*config.Route{rt}

	routes := gw.Routes()
	if len(routes.Routes) != 1 {
		t.Fatalf("routes = %+v", routes.Routes)
	}
	got := routes.Routes[0]
	if !slices.Equal(got.ModelFamilies, []string{"anthropic", "glm", "openai"}) {
		t.Fatalf("route modelFamilies = %v, want sorted dedup", got.ModelFamilies)
	}
	familiesByModel := map[string]string{}
	for _, target := range got.Targets {
		familiesByModel[target.Model] = target.ModelFamily
	}
	if familiesByModel["openai-a"] != "openai" || familiesByModel["glm-a"] != "glm" || familiesByModel["anth-a"] != "anthropic" || familiesByModel["unknown"] != "" {
		t.Fatalf("target model families = %+v", familiesByModel)
	}

	plans := gw.Plans()
	if len(plans.Plans) != 2 {
		t.Fatalf("plans = %+v", plans.Plans)
	}
	p1Status := plans.Plans[0]
	if p1Status.ID != "p1" {
		t.Fatalf("first plan = %s", p1Status.ID)
	}
	if !slices.Equal(p1Status.ModelFamilies, []string{"glm", "openai"}) {
		t.Fatalf("plan modelFamilies = %v", p1Status.ModelFamilies)
	}
	if p1Status.ModelFamilyByModel["glm-a"] != "glm" || p1Status.ModelFamilyByModel["openai-a"] != "openai" {
		t.Fatalf("plan modelFamilyByModel = %+v", p1Status.ModelFamilyByModel)
	}
	if _, ok := p1Status.ModelFamilyByModel["unknown"]; ok {
		t.Fatalf("unknown model should be omitted from plan modelFamilyByModel: %+v", p1Status.ModelFamilyByModel)
	}
}
