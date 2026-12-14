import { describe, expect, it } from "vitest";
import {
  STALL_CRITICAL_SEC,
  STALL_WARNING_SEC,
  computeStallState,
  formatSilenceDuration,
} from "./stallDetection.js";

describe("computeStallState", () => {
  it("returns none when not running or waiting for user input", () => {
    expect(
      computeStallState({
        status: "idle",
        hasPendingInteractions: false,
        lastSignalAtSec: 1000,
        nowSec: 1300,
      })
    ).toEqual({ level: "none", silentSec: 0 });

    expect(
      computeStallState({
        status: "running",
        hasPendingInteractions: true,
        lastSignalAtSec: 1000,
        nowSec: 1300,
      })
    ).toEqual({ level: "none", silentSec: 0 });

    expect(
      computeStallState({
        status: "error",
        hasPendingInteractions: false,
        lastSignalAtSec: 1000,
        nowSec: 1300,
      })
    ).toEqual({ level: "none", silentSec: 0 });
  });

  it("escalates from none -> warning (60s) -> critical (180s)", () => {
    expect(
      computeStallState({
        status: "running",
        hasPendingInteractions: false,
        lastSignalAtSec: 1000,
        nowSec: 1000 + STALL_WARNING_SEC - 1,
      })
    ).toEqual({ level: "none", silentSec: 59 });

    expect(
      computeStallState({
        status: "running",
        hasPendingInteractions: false,
        lastSignalAtSec: 1000,
        nowSec: 1000 + STALL_WARNING_SEC,
      })
    ).toEqual({ level: "warning", silentSec: 60 });

    expect(
      computeStallState({
        status: "running",
        hasPendingInteractions: false,
        lastSignalAtSec: 1000,
        nowSec: 1000 + STALL_CRITICAL_SEC,
      })
    ).toEqual({ level: "critical", silentSec: 180 });
  });

  it("clamps negative clock skew safely to 0s", () => {
    expect(
      computeStallState({
        status: "running",
        hasPendingInteractions: false,
        lastSignalAtSec: 1200,
        nowSec: 1100,
      })
    ).toEqual({ level: "none", silentSec: 0 });
  });
});

describe("formatSilenceDuration", () => {
  it("formats seconds, minutes+seconds, and hours cleanly", () => {
    expect(formatSilenceDuration(45)).toBe("45s");
    expect(formatSilenceDuration(60)).toBe("1m");
    expect(formatSilenceDuration(75)).toBe("1m 15s");
    expect(formatSilenceDuration(180)).toBe("3m");
    expect(formatSilenceDuration(185)).toBe("3m 5s");
    expect(formatSilenceDuration(3665)).toBe("1h 1m");
  });
});
