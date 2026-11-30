/**
 * Dialogs — the app's own confirm, prompt and message dialogs, in place of window.confirm,
 * window.prompt and window.alert. In the desktop app the browser's dialogs carry the webview's
 * origin as their title ("wails.localhost says"); these use ModalDialog and look like the rest of
 * the UI on the website too.
 *
 * Mount <DialogHost /> once; then `await askConfirm(…)`, `await askText(…)` or `await tell(…)`
 * from anywhere. Requests queue, and each resolves once: Cancel, Escape, the close button and a
 * click outside all count as "no".
 */
import { FormEvent, useEffect, useId, useRef, useState, useSyncExternalStore } from "react";
import { ModalDialog } from "./ModalDialog";

interface DialogOptions {
  /** The dialog's heading. */
  title?: string;
  /** Text of the button that says yes. */
  confirmLabel?: string;
  cancelLabel?: string;
  /** Marks the yes button as destructive; focus then starts on Cancel. */
  danger?: boolean;
}

type Request =
  | { kind: "confirm"; message: string; opts: DialogOptions; resolve: (ok: boolean) => void }
  | { kind: "text"; message: string; initial: string; opts: DialogOptions; resolve: (value: string | null) => void }
  | { kind: "tell"; message: string; opts: DialogOptions; resolve: () => void };

let queue: Request[] = [];
const listeners = new Set<() => void>();

function push(req: Request) {
  queue = [...queue, req];
  listeners.forEach((l) => l());
}

function shift() {
  queue = queue.slice(1);
  listeners.forEach((l) => l());
}

/** Asks a yes/no question. Resolves true only for the confirm button. */
export function askConfirm(message: string, opts: DialogOptions = {}): Promise<boolean> {
  return new Promise((resolve) => push({ kind: "confirm", message, opts, resolve }));
}

/** Asks for a line of text. Resolves null when dismissed. */
export function askText(message: string, initial = "", opts: DialogOptions = {}): Promise<string | null> {
  return new Promise((resolve) => push({ kind: "text", message, initial, opts, resolve }));
}

/** Shows a message with one button. */
export function tell(message: string, opts: DialogOptions = {}): Promise<void> {
  return new Promise((resolve) => push({ kind: "tell", message, opts, resolve }));
}

function defaultTitle(req: Request): string {
  if (req.opts.title) return req.opts.title;
  if (req.kind === "confirm") return "Are you sure?";
  if (req.kind === "text") return "Enter a value";
  return "ourchive";
}

export function DialogHost() {
  const current = useSyncExternalStore(
    (onChange) => {
      listeners.add(onChange);
      return () => listeners.delete(onChange);
    },
    () => queue[0] ?? null,
    () => null,
  );
  // A new key per request remounts the dialog, so each one opens fresh.
  const keys = useRef(new WeakMap<Request, number>());
  const nextKey = useRef(0);
  if (!current) return null;
  if (!keys.current.has(current)) keys.current.set(current, ++nextKey.current);
  return <RequestDialog key={keys.current.get(current)} req={current} />;
}

function RequestDialog({ req }: { req: Request }) {
  const [open, setOpen] = useState(true);
  const [value, setValue] = useState(req.kind === "text" ? req.initial : "");
  const answer = useRef(false);
  const text = useRef(value);
  const settled = useRef(false);
  const focusRef = useRef<HTMLInputElement & HTMLButtonElement>(null);
  const inputId = useId();

  // ModalDialog (a child, so its effect runs first) has opened the dialog by now, and opening
  // focuses its first control, the close button. Start on the field, on Cancel before something
  // destructive, and on the main button otherwise.
  useEffect(() => {
    focusRef.current?.focus();
    if (req.kind === "text") focusRef.current?.select();
  }, [req]);

  // A button records the answer and closes the dialog; the dialog's close event (also sent for
  // Escape, the close button and a click outside) then resolves the request. Closing it, rather
  // than unmounting it open, gives focus back to whatever opened it.
  function choose(yes: boolean) {
    answer.current = yes;
    setOpen(false);
  }

  function finish() {
    if (settled.current) return;
    settled.current = true;
    if (req.kind === "confirm") req.resolve(answer.current);
    else if (req.kind === "text") req.resolve(answer.current ? text.current : null);
    else req.resolve();
    shift();
  }

  function submit(e: FormEvent) {
    e.preventDefault();
    choose(true);
  }

  const danger = Boolean(req.opts.danger);
  const yes = req.opts.confirmLabel ?? (req.kind === "tell" ? "OK" : req.kind === "text" ? "Save" : "Continue");
  return (
    <ModalDialog open={open} title={defaultTitle(req)} onClose={finish}>
      <form className="form-stack" onSubmit={submit}>
        {req.kind === "text" ? (
          <div className="field">
            <label htmlFor={inputId}>{req.message}</label>
            <input
              id={inputId}
              ref={focusRef}
              type="text"
              value={value}
              onChange={(e) => {
                text.current = e.target.value;
                setValue(e.target.value);
              }}
            />
          </div>
        ) : (
          <p className="page-sub" style={{ marginTop: 0, whiteSpace: "pre-line" }}>
            {req.message}
          </p>
        )}
        <div className="modal-actions">
          {req.kind !== "tell" && (
            <button type="button" className="btn" ref={danger && req.kind === "confirm" ? focusRef : undefined} onClick={() => choose(false)}>
              {req.opts.cancelLabel ?? "Cancel"}
            </button>
          )}
          <button
            type="submit"
            className={danger ? "btn btn-danger" : "btn btn-primary"}
            ref={req.kind === "text" || (danger && req.kind === "confirm") ? undefined : focusRef}
          >
            {yes}
          </button>
        </div>
      </form>
    </ModalDialog>
  );
}
