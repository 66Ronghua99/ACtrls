import type { SessionSummary } from "@hydra/protocol";
import { DEFAULT_LOCALE, translate, type Locale } from "../i18n/index.js";

export const STALL_WARNING_SEC = 60;
export const STALL_CRITICAL_SEC = 180;

export type StallLevel = "none" | "warning" | "critical";

export interface StallState {
  level: StallLevel;
  silentSec: number;
}

export function computeStallState(params: {
  status: SessionSummary["status"];
  hasPendingInteractions: boolean;
  lastSignalAtSec: number;
  nowSec: number;
  warningSec?: number;
  criticalSec?: number;
}): StallState {
  const warningSec = params.warningSec ?? STALL_WARNING_SEC;
  const criticalSec = params.criticalSec ?? STALL_CRITICAL_SEC;
  if (
    params.status !== "running" ||
    params.hasPendingInteractions ||
    !params.lastSignalAtSec ||
    params.lastSignalAtSec <= 0
  ) {
    return { level: "none", silentSec: 0 };
  }
  const silentSec = Math.max(0, Math.floor(params.nowSec - params.lastSignalAtSec));
  if (silentSec >= criticalSec) {
    return { level: "critical", silentSec };
  }
  if (silentSec >= warningSec) {
    return { level: "warning", silentSec };
  }
  return { level: "none", silentSec };
}

export function formatSilenceDuration(
  totalSec: number,
  locale: Locale = DEFAULT_LOCALE
): string {
  const sec = Math.max(0, Math.floor(totalSec));
  if (sec < 60) {
    return translate(locale, "stall.seconds", { sec });
  }
  const mins = Math.floor(sec / 60);
  const remSec = sec % 60;
  if (mins < 60) {
    return remSec > 0
      ? translate(locale, "stall.minutesSeconds", { min: mins, sec: remSec })
      : translate(locale, "stall.minutes", { min: mins });
  }
  const hrs = Math.floor(mins / 60);
  const remMins = mins % 60;
  return remMins > 0
    ? translate(locale, "stall.hoursMinutes", { hr: hrs, min: remMins })
    : translate(locale, "stall.hours", { hr: hrs });
}
