// The editor engine: canvas rendering, pan and zoom, drawing, drag and resize, keyboard shortcuts and the live
// connection to the server. Panels and menus are Svelte components (../components); this runs first (../main.ts)
// and hands them their data through window.weft (../lib/bridge.svelte.ts). Shared state is ./state.ts; state used
// by one module only is kept in that module.
//
// Each module's setup() registers its listeners and initial state, in the order the editor has always started up.
import { setup as coreSetup } from "./core.ts";
import { setup as inspectorSetup } from "./inspector.ts";
import { setup as viewSetup } from "./view.ts";
import { setup as pointerSetup } from "./pointer.ts";
import { setup as pagesSetup } from "./pages.ts";
import { setup as projectsSetup } from "./projects.ts";
import { setup as cmdkSetup } from "./cmdk.ts";
import { setup as dashboardSetup } from "./dashboard.ts";
import { setup as keyboardSetup } from "./keyboard.ts";
import { setup as chromeSetup } from "./chrome.ts";
import { setup as syncSetup } from "./sync.ts";
import { setup as commentsSetup } from "./comments.ts";
import { setup as imageAddSetup } from "./imageAdd.ts";
import { setup as workspaceSetup } from "./workspace.ts";
import { setup as startupSetup } from "./startup.ts";

coreSetup();
inspectorSetup();
viewSetup();
pointerSetup();
pagesSetup();
projectsSetup();
cmdkSetup();
dashboardSetup();
keyboardSetup();
chromeSetup();
syncSetup();
commentsSetup();
imageAddSetup();
workspaceSetup();
startupSetup();
