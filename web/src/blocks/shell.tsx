import { Crab, Sprite, ViewIcon } from "./workbench-icons";
import { mapSignal } from "meowjsx/signal";
import {
  AppBar, AppBarIdentity, AppBarTitle, Card, CardContent, PageFrame, PageFrameHeader,
  Sidebar, SidebarHeader, SidebarFooter,
} from "meowtail";
import { snapshot, theme } from "../data";
import { refreshGateway, runGatewayAction } from "../gateway-store";
import { activeView, selectGatewaySection, type View } from "../navigation";
import { RequestsView } from "./requests-view";
import { GatewayView } from "./gateway-view";
import { RulesView } from "./rules-view";
import { DaemonView } from "./daemon-view";
import { OffloadView } from "./offload-view";
import { SettingsView } from "./settings-view";

const labels: Record<View, string> = {
  requests: "Requests", gateway: "Gateway", offload: "Offload", rules: "Rules", daemon: "Daemon", settings: "Settings",
};

function destinations(views: View[], selected: View) {
  return views.map(view => <a href={`#${view}`} aria-current={view === selected ? "page" : undefined}><ViewIcon view={view}/>{labels[view]}</a>);
}

function destination(view: View) {
  switch (view) {
    case "gateway": return <GatewayView onSelect={selectGatewaySection} onAction={runGatewayAction} onRefresh={refreshGateway}/>;
    case "offload": return <OffloadView/>;
    case "rules": return <RulesView/>;
    case "daemon": return <DaemonView/>;
    case "settings": return <SettingsView/>;
    default: return <RequestsView/>;
  }
}

export function Shell() {
  return <div class="shell">
    <Sprite/>
    <Sidebar aria-label="Crabbro navigation">
      <SidebarHeader><div class="brand"><Crab/>Crabbro <small>CONTROL PLANE</small></div></SidebarHeader>
      {mapSignal(activeView, selected => <nav aria-label="Workbench">
        <p>Work</p>
        {destinations(["requests", "gateway", "offload", "rules"], selected)}
        <p>System</p>
        {destinations(["daemon", "settings"], selected)}
      </nav>)}
      <SidebarFooter><Card><CardContent>
        {mapSignal(snapshot, data => <span class="status">● {data.connected ? "Live connection" : "Offline"}</span>)}
        <button class="theme" onClick={() => {
          theme.value = theme.value === "light" ? "dark" : "light";
          document.documentElement.style.colorScheme = theme.value;
        }}>Toggle light / dark</button>
      </CardContent></Card></SidebarFooter>
    </Sidebar>
    <PageFrame variant="inset" scrollOwner="layout" headerPlacement="panel" bodyInset="panel">
      <PageFrameHeader><AppBar surface="none"><AppBarIdentity>
        <AppBarTitle><Crab/>{mapSignal(activeView, view => labels[view])}</AppBarTitle>
      </AppBarIdentity></AppBar></PageFrameHeader>
      <main>{mapSignal(activeView, destination)}</main>
    </PageFrame>
  </div>;
}
