// Entry for the editor page. editor/ is the canvas engine and editor state; it runs first and exposes window.weft
// (see lib/bridge.svelte.ts), which the panels and menus mounted below read.
import "./editor/index.ts"; // first: it sets up window.weft, which the components read
import { mount } from "svelte";
import HistoryPanel from "./components/HistoryPanel.svelte";
import CommentsPanel from "./components/CommentsPanel.svelte";
import CommandPalette from "./components/CommandPalette.svelte";
import LayersPanel from "./components/LayersPanel.svelte";
import PagesList from "./components/PagesList.svelte";
import ProjectMenu from "./components/ProjectMenu.svelte";
import DashContent from "./components/dashboard/DashContent.svelte";
import DashRecent from "./components/dashboard/DashRecent.svelte";
import DashActivity from "./components/dashboard/DashActivity.svelte";
import RightHead from "./components/RightHead.svelte";
import Inspector from "./components/inspector/Inspector.svelte";
import CommentPins from "./components/comments/CommentPins.svelte";
import CommentThread from "./components/comments/CommentThread.svelte";
import ArtboardLabels from "./components/canvas/ArtboardLabels.svelte";
import ContextBar from "./components/canvas/ContextBar.svelte";
import AgentsLayer from "./components/canvas/AgentsLayer.svelte";
import Crumbs from "./components/canvas/Crumbs.svelte";
import ExportMenu from "./components/ExportMenu.svelte";
import FontList from "./components/FontList.svelte";
import Toast from "./components/Toast.svelte";
import RootVars from "./components/RootVars.svelte";
import DashMenu from "./components/dashboard/DashMenu.svelte";
import DashDialog from "./components/dashboard/DashDialog.svelte";
import WorkspacePicker from "./components/desktop/WorkspacePicker.svelte";
import DesktopSettingsModal from "./components/desktop/DesktopSettingsModal.svelte";

// Every mount point is in ui/index.html (test/lint.ts checks the ids exist).
const byId = (id: string) => (document.getElementById(id) as HTMLElement);

mount(HistoryPanel, { target: byId("history-panel") });
mount(CommentsPanel, { target: byId("comments-panel") });
mount(CommandPalette, { target: byId("cmdk") });
mount(LayersPanel, { target: byId("layers") });
mount(PagesList, { target: byId("pages") });
mount(ProjectMenu, { target: byId("project-menu") });
mount(DashContent, { target: byId("dash-content") });
mount(DashRecent, { target: byId("dash-recent-list") });
mount(DashActivity, { target: byId("dash-activity") });
mount(RightHead, { target: byId("right-head") });
mount(Inspector, { target: byId("inspector") });
mount(CommentPins, { target: byId("comment-pins") });
mount(CommentThread, { target: byId("comment-thread") });
mount(ArtboardLabels, { target: byId("labels") });
mount(ContextBar, { target: byId("ctx-bar") });
mount(AgentsLayer, { target: byId("agents") });
mount(Crumbs, { target: byId("crumbs") });
mount(ExportMenu, { target: byId("export-menu") });
mount(FontList, { target: byId("font-families") });
mount(Toast, { target: byId("toast") });
mount(RootVars, { target: byId("root-vars") });
mount(DashMenu, { target: byId("dash-menu") });
mount(DashDialog, { target: byId("dash-modal") });
mount(WorkspacePicker, { target: byId("workspace-picker") });
mount(DesktopSettingsModal, { target: byId("desktop-settings-modal") });

// The editor engine (src/editor) starts first (this module loads after it), so it may already have sent data, or the user may
// have opened the palette, before these components listened. Replay the current state now.
const replay = (type: string) => window.weft.events.dispatchEvent(new Event(type));
replay("history");
replay("comments");
replay("layers");
replay("pages");
if (!byId("project-menu").hidden) replay("project-menu");
if (!byId("dashboard").hidden) replay("dashboard");
replay("right-head");
replay("inspector");
replay("overlay");
replay("fonts");
replay("toast");
replay("root-vars");
if (!byId("dash-modal").hidden) replay("dash-modal");
if (!byId("export-menu").hidden) replay("export-menu");
replay("comment-pins");
replay("comment-thread");
if (!byId("cmdk").hidden) replay("cmdk-open");
replay("desktop-state");
