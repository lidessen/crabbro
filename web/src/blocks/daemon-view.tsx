import { Icon } from "./workbench-icons";
import { mapSignal } from "meowjsx/signal";
import { Button,Card,CardContent,CardHeader,CardTitle } from "meowtail";
import { snapshot } from "../data";
import { loadSnapshot } from "../bridge";
export function DaemonView() { return mapSignal(snapshot,s => <div><div class="grid"><Card><CardHeader><CardTitle>Daemon</CardTitle></CardHeader><CardContent><p>{s.connected ? "Connected" : "Offline"}</p><p>Version: {String(s.status.version ?? "Unknown")}</p><p>{s.error ?? ""}</p></CardContent></Card><Card><CardHeader><CardTitle>Proxy and gateway</CardTitle></CardHeader><CardContent><p>Proxy: {String(s.status.proxyAddr ?? ":23880")}</p><p>Gateway: {String(s.status.gatewayAddr ?? ":23881")}</p><p>MITM CA: {s.status.mitmCertInstalled ? "Trusted" : "Not verified"}</p><p>UDS: {s.udsPath ?? "Unavailable"}</p></CardContent></Card></div><p><Button onClick={() => { void loadSnapshot().then(v => snapshot.value=v); }}><Icon name="replay"/>Refresh</Button></p></div>); }
