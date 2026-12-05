import { mapSignal } from "meowjsx/signal";
import { AppBar,AppBarIdentity,AppBarTitle,Card,CardContent,PageFrame,PageFrameHeader,Sidebar,SidebarHeader,SidebarFooter } from "meowtail";
import { activeView,snapshot,theme,type View } from "../data";
import { RequestsView } from "./requests-view";
import { GatewayView } from "./gateway-view";
import { RulesView } from "./rules-view";
import { DaemonView } from "./daemon-view";
const views:View[]=["requests","gateway","rules","daemon"];
export function Shell() { return <div class="shell"><Sidebar aria-label="Crabbro navigation"><SidebarHeader><div class="brand">Crabbro <small>CONTROL PLANE</small></div></SidebarHeader><nav><p>WORK</p>{views.slice(0,3).map(v => <button onClick={() => activeView.value=v}>{v}</button>)}<p>SYSTEM</p><button onClick={() => activeView.value="daemon"}>Daemon</button></nav><SidebarFooter><Card><CardContent>{mapSignal(snapshot,s => <span class="status">● {s.connected ? "Live connection" : "Demo mode"}</span>)}<button class="theme" onClick={() => { theme.value=theme.value === "light" ? "dark" : "light"; document.documentElement.style.colorScheme=theme.value; }}>Toggle light / dark</button></CardContent></Card></SidebarFooter></Sidebar><PageFrame variant="inset" scrollOwner="layout" headerPlacement="panel" bodyInset="panel"><PageFrameHeader><AppBar surface="none"><AppBarIdentity><AppBarTitle>{mapSignal(activeView,v => v[0].toUpperCase()+v.slice(1))}</AppBarTitle></AppBarIdentity></AppBar></PageFrameHeader><main>{mapSignal(activeView,v => v === "requests" ? <RequestsView/> : v === "gateway" ? <GatewayView/> : v === "rules" ? <RulesView/> : <DaemonView/>)}</main></PageFrame></div>; }
