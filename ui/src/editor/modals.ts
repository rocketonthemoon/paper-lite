// Modal dialog helpers (#dash-modal, rendered by ../components/dashboard/DashDialog.svelte)
// and async prompt/confirm adapters that fall back to native browser dialogs in web mode
// while routing to the HTML modal inside Wails WebView (where window.prompt/confirm are absent).
import { ed } from "./state.ts";
import type { DashModalOpts } from "./state.ts";
import { $ } from "./core.ts";
import { isDesktop } from "../lib/desktop.ts";

export const dashModal = $("#dash-modal");

export function closeDashModal(submitted = false) {
  const onCancel = !submitted ? ed.dashModalOpts?.onCancel : undefined;
  dashModal.hidden = true;
  ed.dashModalOpts = null;
  window.weft.events.dispatchEvent(new Event("dash-modal"));
  onCancel?.();
}

export function openDashModal({ title, message = "", value = "", okText, danger = false, input = true, onOk, onCancel }: DashModalOpts) {
  ed.dashModalOpts?.onCancel?.();
  ed.dashModalOpts = { title, message, value, okText, danger, input, onOk, onCancel };
  dashModal.hidden = false;
  window.weft.events.dispatchEvent(new Event("dash-modal"));
}

export function promptText(
  title: string,
  defaultValue?: string,
  opts?: { message?: string, okText?: string },
): Promise<string | null> {
  if (!isDesktop()) {
    return Promise.resolve(defaultValue !== undefined ? window.prompt(title, defaultValue) : window.prompt(title));
  }
  return new Promise((resolve) => {
    let settled = false;
    openDashModal({
      title,
      message: opts?.message ?? "",
      value: defaultValue ?? "",
      okText: opts?.okText ?? "OK",
      input: true,
      onOk: (v) => {
        if (settled) return;
        settled = true;
        resolve(typeof v === "string" ? v : null);
      },
      onCancel: () => {
        if (settled) return;
        settled = true;
        resolve(null);
      },
    });
  });
}

export function confirmAction(
  message: string,
  opts?: { title?: string, okText?: string, danger?: boolean },
): Promise<boolean> {
  if (!isDesktop()) {
    return Promise.resolve(window.confirm(message));
  }
  return new Promise((resolve) => {
    let settled = false;
    openDashModal({
      title: opts?.title ?? "Confirm",
      message,
      okText: opts?.okText ?? "Continue",
      danger: Boolean(opts?.danger),
      input: false,
      onOk: () => {
        if (settled) return;
        settled = true;
        resolve(true);
      },
      onCancel: () => {
        if (settled) return;
        settled = true;
        resolve(false);
      },
    });
  });
}
