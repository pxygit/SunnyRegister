import type { RefObject } from "react";
import gsap from "gsap";
import { useGSAP } from "@gsap/react";

gsap.registerPlugin(useGSAP);

const REDUCED_MOTION = "(prefers-reduced-motion: reduce)";

function shouldReduceMotion() {
  return typeof window !== "undefined" && window.matchMedia(REDUCED_MOTION).matches;
}

export function useTopBarGsap(rootRef: RefObject<HTMLElement | null>, activeKey: string) {
  useGSAP(
    () => {
      const root = rootRef.current;
      if (!root || shouldReduceMotion()) return;
      const activeNav = root.querySelector<HTMLElement>("[data-sunny-nav-active='true']");
      if (!activeNav) return;

      gsap.fromTo(
        activeNav,
        { scale: 0.96 },
        {
          scale: 1,
          duration: 0.15,
          ease: "power2.out",
          clearProps: "transform",
        },
      );
    },
    { scope: rootRef, dependencies: [activeKey], revertOnUpdate: true },
  );
}
