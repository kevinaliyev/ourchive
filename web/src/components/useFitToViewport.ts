import { useLayoutEffect, type RefObject } from "react";

/** Room kept between a popover and the window's edges, in CSS pixels. */
const EDGE = 8;

/**
 * Keeps an open popover (a menu positioned under its button) inside the window without moving
 * it: it stays where it opens, gets narrower when the window doesn't have its full width on the
 * side it grows toward, and scrolls inside itself when it's taller than the room below. A
 * popover that sticks out makes the whole page grow scrollbars while it's open, and again each
 * time something inside it expands. `pinned` is the edge the CSS anchors it by: "left" grows to
 * the right, "right" grows to the left. It refits when the window or the content changes size.
 */
export function useFitToViewport(ref: RefObject<HTMLElement | null>, open: boolean, pinned: "left" | "right"): void {
  useLayoutEffect(() => {
    const el = ref.current;
    if (!open || !el) return;
    let frame = 0;
    const fit = () => {
      // Clear any previous horizontal nudge before measuring natural anchor position.
      el.style.transform = "";
      const vw = document.documentElement.clientWidth;
      const vh = document.documentElement.clientHeight;
      el.style.maxWidth = `${Math.max(160, Math.floor(vw - EDGE * 2))}px`;

      const box = el.getBoundingClientRect();
      let shiftX = 0;
      if (box.right > vw - EDGE) {
        shiftX = Math.floor(vw - EDGE - box.right);
      }
      if (box.left + shiftX < EDGE) {
        shiftX = Math.ceil(EDGE - box.left);
      }
      if (shiftX !== 0) {
        el.style.transform = `translateX(${shiftX}px)`;
      }

      const availHeight = Math.floor(vh - EDGE - Math.max(EDGE, box.top));
      el.style.maxHeight = `${Math.max(120, availHeight)}px`;
    };
    fit();
    // Refit on the next frame: writing styles from inside the observer's callback could set it
    // off again in the same frame.
    const refit = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(fit);
    };
    const observer = new ResizeObserver(refit);
    observer.observe(el);
    window.addEventListener("resize", refit);
    window.addEventListener("scroll", refit, true);
    return () => {
      cancelAnimationFrame(frame);
      observer.disconnect();
      window.removeEventListener("resize", refit);
      window.removeEventListener("scroll", refit, true);
      el.style.maxWidth = "";
      el.style.maxHeight = "";
      el.style.transform = "";
    };
  }, [ref, open, pinned]);
}
