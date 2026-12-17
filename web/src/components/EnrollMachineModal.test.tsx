import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { EnrollMachineModal } from "./EnrollMachineModal.js";

describe("EnrollMachineModal", () => {
  it("renders accessible dialog with fingerprint, enrollment command, and action buttons", () => {
    const html = renderToStaticMarkup(
      React.createElement(EnrollMachineModal, {
        enroll: {
          command: "hydra-agent enroll --hub https://hub.example.com --token tok_abc123",
          fingerprint: "SHA256:9f86d081884c7d659a2feaa0c55ad015",
          expiresAt: 1700000600,
        },
        onClose: () => {},
      })
    );

    expect(html).toContain('role="dialog"');
    expect(html).toContain('aria-modal="true"');
    expect(html).toContain('aria-label="Enroll New Machine"');
    expect(html).toContain("Enroll New Machine (10-min one-time token)");
    expect(html).toContain("Owner key fingerprint: SHA256:9f86d081884c7d659a2feaa0c55ad015");
    expect(html).toContain(
      "hydra-agent enroll --hub https://hub.example.com --token tok_abc123"
    );
    expect(html).toContain("Copy Command");
    expect(html).toContain("Close");
  });
});
