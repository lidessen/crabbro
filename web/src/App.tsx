import { mapSignal } from "meowjsx/signal";
import { activeView } from "./navigation";
import { Shell } from "./blocks/shell";
import { RequestsView } from "./blocks/requests-view";
export function App() { return mapSignal(activeView,v=>v==="requests"?<RequestsView/>:<Shell/>); }
