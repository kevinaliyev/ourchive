/**
 * AppSignIn — "Sign in with the Ourchive app" on the hub website's sign-in page (never rendered
 * inside the app itself).
 *
 * The button hands `ourchive://signin?hub=<this site>` to the browser. The app asks for one click,
 * then opens this site in the default browser, already signed in with the identity (the key the
 * app keeps). Nothing on this page proves anything to the hub: the app gets a one-time code from
 * the hub itself and opens it in the browser.
 *   - If the default browser is this one, a new tab lands signed in. This tab checks the hub every
 *     couple of seconds and goes on by itself.
 *   - If it's another browser, that one gets signed in instead; the waiting text says so.
 *   - If the page keeps focus for a few seconds, the app probably isn't installed: offer it.
 */
import { useEffect, useRef, useState } from "react";
import { Download, KeyRound } from "lucide-react";
import { api, User } from "../api";
import { appSignInLink } from "../platform";
import { assetFor, detectOS, formatSize, openViaProtocol, useClientDownload } from "./GetApp";

type Phase = "idle" | "opening" | "waiting" | "missing";

/** How long the page waits to lose focus to the app before offering the download. */
const WAIT_FOR_APP_MS = 3000;
/** How often, and for how long, this tab checks whether it got signed in. */
const POLL_MS = 2000;
const POLL_FOR_MS = 2 * 60 * 1000;

export function AppSignIn({ primary, onAuthenticated }: { primary: boolean; onAuthenticated: (u: User) => void }) {
  const [phase, setPhase] = useState<Phase>("idle");
  const [attempt, setAttempt] = useState(0);
  const onAuthRef = useRef(onAuthenticated);
  useEffect(() => {
    onAuthRef.current = onAuthenticated;
  }, [onAuthenticated]);

  // While the app works, see whether this browser got signed in (when it's the default browser).
  useEffect(() => {
    if (attempt === 0) return;
    let alive = true;
    const started = Date.now();
    const check = () => {
      if (!alive) return;
      if (Date.now() - started > POLL_FOR_MS) {
        stop();
        return;
      }
      void api
        .authStatus()
        .then((st) => {
          if (alive && st.user) {
            stop();
            onAuthRef.current(st.user);
          }
        })
        .catch(() => {});
    };
    const timer = window.setInterval(check, POLL_MS);
    // Coming back from the app's prompt or the new tab: check at once.
    window.addEventListener("focus", check);
    function stop() {
      alive = false;
      window.clearInterval(timer);
      window.removeEventListener("focus", check);
    }
    return stop;
  }, [attempt]);

  async function start() {
    setPhase("opening");
    setAttempt((n) => n + 1);
    const opened = await openViaProtocol(appSignInLink(), WAIT_FOR_APP_MS);
    setPhase(opened ? "waiting" : "missing");
  }

  return (
    <div className="app-signin">
      <button
        type="button"
        className={primary ? "btn btn-primary" : "btn"}
        disabled={phase === "opening"}
        aria-describedby="app-signin-status"
        onClick={() => void start()}
      >
        <KeyRound size={14} strokeWidth={1.6} />
        <span>{phase === "opening" ? "Opening the ourchive app…" : "Sign in with the ourchive app"}</span>
      </button>
      <div id="app-signin-status" role="status">
        {phase === "waiting" && (
          <p className="field-hint">
            Confirm in the ourchive app. It opens this site in your default browser, already signed in. If your
            default browser isn&apos;t this one, that browser is signed in instead.
          </p>
        )}
        {phase === "missing" && <MissingApp />}
      </div>
    </div>
  );
}

/** "Don't have the app? Get it", with this hub's download for this computer. */
function MissingApp() {
  const { info } = useClientDownload();
  const asset = assetFor(info, detectOS());
  return (
    <p className="field-hint">
      Nothing opened? If your browser asked to open ourchive, allow it. Don&apos;t have the app?{" "}
      {asset ? (
        <a href={asset.url} download={asset.filename} rel="noopener">
          <Download size={12} strokeWidth={1.6} style={{ verticalAlign: "-2px" }} /> Get it for {asset.label}
          {asset.size ? ` (${formatSize(asset.size)})` : ""}
        </a>
      ) : info?.release_url ? (
        <a href={info.release_url} target="_blank" rel="noopener noreferrer">
          Get it
        </a>
      ) : (
        <span>Ask your hub&apos;s admin where to get it.</span>
      )}{" "}
      Already have an identity on another computer? Restore it in the app from your backup file or recovery
      phrase.
    </p>
  );
}
