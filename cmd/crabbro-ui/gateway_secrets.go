package main

import (
	"fmt"

	"github.com/egoist/mygo/ui"
)

func (a *app) gwSecretsCard(c *ui.Context, p *palette, st store) {
	secrets := st.gwSecrets
	a.gwCard(c, p, "secrets", "Stored credentials", iconLock, func() {
		if st.gwSecretsFetch == gwUnknown {
			tag(c, p, "Secrets unknown")
			return
		}
		tag(c, p, fmt.Sprintf("%d stored", len(secrets)))
		if st.gwSecretsFetch == gwStale {
			gwStaleTag(c, p)
		}
	}, func() {
		caption(c, p, "Store an API key")
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.TextInput(c.Key("gw-sec-name"), &a.gwSecretName).Placeholder("Credential name").Width(160)
			ui.TextInput(c.Key("gw-sec-val"), &a.gwSecretVal).Placeholder("API key value").Password().Grow(1).MinWidth(120)
			a.fillButton(c, "gw-sec-save", "Save", iconSave, a.gwSecretName == "" || a.gwSecretVal == "").
				Clicked(func() {
					name := a.gwSecretName
					val := a.gwSecretVal
					a.gwSecretVal = ""
					a.actSaveSecret(name, val)
				})
		})
		hairline(c, p)
		if !gwFreshnessNote(c, p, st.gwSecretsFetch, "secrets", "Credentials unknown: crabbrod has not answered the secrets request, so none is asserted stored or absent.") {
			return
		}
		for _, sec := range secrets {
			s := sec
			ui.Row(c.Key("gw-sec:" + s.Name)).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Text(c, s.Name).FontSize(12.5).Font(mono()).TextColor(p.text).SingleLine().Grow(1).MinWidth(60)
				ui.Text(c, fmt.Sprintf("%d B · %s", s.SizeBytes, s.UpdatedAt.Local().Format("2006-01-02 15:04"))).
					FontSize(11).Font(mono()).TextColor(p.faint).SingleLine()
				remove := a.ghostButton(c, "gw-sec-del:"+s.Name, "", iconTrash)
				ui.Element(remove).Label("Delete " + s.Name).Tooltip("Delete credential")
				remove.Clicked(func() { a.actDeleteSecret(s.Name) })
			})
		}
		if len(secrets) == 0 {
			ui.Text(c, "No secrets stored yet under ~/.crabbro/secrets/.").FontSize(13).TextColor(p.muted).FillWidth()
		}
	})
}
