import { mapSignal } from "meowjsx/signal";
import { Button,Card,CardContent,Table } from "meowtail";
import { snapshot,toggleRule } from "../data";
import { setRuleEnabled } from "../bridge";
export function RulesView() { return mapSignal(snapshot,s => <div><Card><CardContent><Table aria-label="Rules" columns={[{id:"name",header:"Rule"},{id:"scope",header:"Match scope"},{id:"priority",header:"Priority"},{id:"action",header:"Action"}]} rows={s.rules.map(r => ({id:r.id,cells:[r.name || r.id,"Configured",String(r.priority),<Button onClick={() => { if (!s.connected) { snapshot.value={...s,rules:toggleRule(s.rules,r.id)}; return; } void setRuleEnabled(r.id,!r.enabled).then(updated => snapshot.value={...snapshot.value,rules:snapshot.value.rules.map(x => x.id===updated.id ? updated : x)}).catch(e => alert(String(e))); }}>{r.enabled ? "Disable" : "Enable"}</Button>]}))}/></CardContent></Card><p class="preview">Staging preview · Rule changes apply through the daemon.</p></div>); }
