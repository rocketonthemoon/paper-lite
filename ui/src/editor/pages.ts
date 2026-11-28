// Pages: the page list model (../components/PagesList.svelte) and the stage's page title.
import { ed } from "./state.ts";
import { $, api } from "./core.ts";

// The page list is ui/src/components/PagesList.svelte (switch, rename, delete); this keeps the title in sync and
// hands it the pages.
export function renderPages() {
  const S = ed.S;
  if (!S) return;
  $("#project-name").textContent = S.name;
  document.title = `${S.name} · weft`;
  window.weft.events.dispatchEvent(new Event("pages"));
}
export function pagesModel() {
  const S = ed.S;
  if (!S) return [];
  return S.pages.map((id) => ({ id, name: S.nodes[id].name, artboards: S.nodes[id].children?.length || 0, current: id === S.rootId }));
}

// Listeners and initial state; ./index.ts runs each module's setup() once, in startup order.
export function setup() {
  $("#add-page").addEventListener("click", () => api("POST", "/api/pages", {}));
}
