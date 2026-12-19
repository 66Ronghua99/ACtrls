import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { HydraClient, VaultKeyManager, WorkroomMessage, WorkroomSummary } from "@hydra/protocol";
import {
  DEFAULT_LOCALE,
  EN_MESSAGES,
  I18nProvider,
  LOCALE_STORAGE_KEY,
  MESSAGES,
  SUPPORTED_LOCALES,
  ZH_CN_MESSAGES,
  applyLocaleToDocument,
  detectBrowserLocale,
  extractPlaceholders,
  formatRelativeTimeCompact,
  formatRelativeTimeVerbose,
  loadLocalePreference,
  normalizeLocale,
  resolveLocaleFromStorageEvent,
  sanitizeStoredLocale,
  saveLocalePreference,
  translate,
  useTranslation,
  type MessageKey,
} from "./index.js";
import { LoginView } from "../components/LoginView.js";
import { AppearanceSection } from "../components/AppearanceSection.js";
import { RoomFeedPanel } from "../components/coworkers/RoomFeedPanel.js";
import { WorkroomsListRail } from "../components/coworkers/WorkroomsListRail.js";
import { WorkroomRightRail } from "../components/coworkers/WorkroomRightRail.js";
import {
  formatWorkroomMemberStatus,
  groupWorkroomsByAttention,
} from "../components/coworkers/coworkerUtils.js";
import { DesktopWorkbench } from "../components/DesktopWorkbench.js";
import { ThemeProvider } from "../theme/index.js";
import { EN_COMMON } from "./locales/en/common.js";
import { EN_AUTH } from "./locales/en/auth.js";
import { EN_WORKSPACE } from "./locales/en/workspace.js";
import { EN_CHAT } from "./locales/en/chat.js";
import { EN_COWORKERS } from "./locales/en/coworkers.js";

describe("i18n catalog integrity (key-parity, placeholder-parity, non-empty)", () => {
  it("has exact key parity between en and zh-CN with zero empty values", () => {
    const enKeys = Object.keys(EN_MESSAGES).sort();
    const zhKeys = Object.keys(ZH_CN_MESSAGES).sort();
    expect(zhKeys).toEqual(enKeys);
    expect(enKeys.length).toBeGreaterThan(50);

    for (const locale of SUPPORTED_LOCALES) {
      const dict = MESSAGES[locale];
      for (const key of enKeys as MessageKey[]) {
        expect(typeof dict[key]).toBe("string");
        expect(dict[key].trim().length, `empty translation for ${locale}:${key}`).toBeGreaterThan(0);
      }
    }
  });

  it("has zero duplicate keys across domain catalog modules", () => {
    const domains = [EN_COMMON, EN_AUTH, EN_WORKSPACE, EN_CHAT, EN_COWORKERS];
    const seen = new Set<string>();
    const duplicates: string[] = [];
    for (const domain of domains) {
      for (const key of Object.keys(domain)) {
        if (seen.has(key)) duplicates.push(key);
        seen.add(key);
      }
    }
    expect(duplicates).toEqual([]);
  });

  it("maintains identical interpolation placeholders between en and zh-CN", () => {
    for (const key of Object.keys(EN_MESSAGES) as MessageKey[]) {
      const enPlaceholders = extractPlaceholders(EN_MESSAGES[key]);
      const zhPlaceholders = extractPlaceholders(ZH_CN_MESSAGES[key]);
      expect(zhPlaceholders, `placeholder mismatch on key "${key}"`).toEqual(enPlaceholders);
    }
  });
});

describe("i18n prototype-chain & interpolation security", () => {
  it("uses Object.hasOwn for dictionary lookups and placeholder params (immune to __proto__/constructor/toString)", () => {
    expect(translate("en", "toString")).toBe("toString");
    expect(translate("zh-CN", "constructor")).toBe("constructor");
    expect(translate("en", "__proto__")).toBe("__proto__");
    expect(translate("zh-CN", "hasOwnProperty")).toBe("hasOwnProperty");

    // Placeholder names matching Object.prototype properties are NOT resolved from prototype
    expect(translate("en", "locale.switchTo", {})).toBe("Switch language to {{lang}}");
    expect(
      translate("en", "nav.collapseProject", {
        name: "Hydra",
      })
    ).toBe("Collapse Hydra");

    // Interpolation leaves HTML tags as plain string characters (never parses HTML)
    expect(
      translate("zh-CN", "nav.collapseProject", {
        name: "<img src=x onerror=alert(1)>",
      })
    ).toBe("收起 <img src=x onerror=alert(1)>");
  });
});

describe("i18n locale detection, storage, and document lang sync", () => {
  it("normalizes browser BCP-47 language tags and rejects unsafe/unknown inputs", () => {
    expect(normalizeLocale("en")).toBe("en");
    expect(normalizeLocale("en-US")).toBe("en");
    expect(normalizeLocale("zh")).toBe("zh-CN");
    expect(normalizeLocale("zh-CN")).toBe("zh-CN");
    expect(normalizeLocale("zh-Hans-CN")).toBe("zh-CN");
    expect(normalizeLocale("zh-SG")).toBe("zh-CN");
    expect(normalizeLocale("zh_CN")).toBe("zh-CN");
    expect(normalizeLocale("fr-FR")).toBeNull();
    expect(normalizeLocale("__proto__")).toBeNull();
    expect(normalizeLocale("")).toBeNull();
    expect(normalizeLocale(null)).toBeNull();

    expect(sanitizeStoredLocale("en")).toBe("en");
    expect(sanitizeStoredLocale("zh-CN")).toBe("zh-CN");
    expect(sanitizeStoredLocale("zh-cn")).toBe("zh-CN");
    expect(sanitizeStoredLocale("zh-TW")).toBeNull();
    expect(sanitizeStoredLocale("constructor")).toBeNull();
  });

  it("detects locale from navigator.languages preference order and falls back to en", () => {
    expect(detectBrowserLocale({ languages: ["fr-FR", "zh-CN", "en-US"], language: "en" })).toBe(
      "zh-CN"
    );
    expect(detectBrowserLocale({ languages: ["en-GB", "zh-CN"], language: "zh-CN" })).toBe("en");
    expect(detectBrowserLocale({ languages: [], language: "zh-Hans" })).toBe("zh-CN");
    expect(detectBrowserLocale({ languages: ["ja-JP"], language: "ja-JP" })).toBe(DEFAULT_LOCALE);
    expect(detectBrowserLocale(null)).toBe(DEFAULT_LOCALE);
  });

  it("loads/saves hydra.locale safely and tolerates localStorage errors", () => {
    const map = new Map<string, string>();
    const memStorage: Pick<Storage, "getItem" | "setItem"> = {
      getItem: (k) => map.get(k) ?? null,
      setItem: (k, v) => {
        map.set(k, v);
      },
    };

    // First visit with no stored value -> uses browser locale
    expect(loadLocalePreference(memStorage, { language: "zh-CN" })).toBe("zh-CN");

    // Explicit save persists under hydra.locale and overrides browser locale
    saveLocalePreference("en", memStorage);
    expect(map.get(LOCALE_STORAGE_KEY)).toBe("en");
    expect(loadLocalePreference(memStorage, { language: "zh-CN" })).toBe("en");

    saveLocalePreference("zh-CN", memStorage);
    expect(map.get(LOCALE_STORAGE_KEY)).toBe("zh-CN");
    expect(loadLocalePreference(memStorage, { language: "en-US" })).toBe("zh-CN");

    // Corrupted stored value falls back to browser detection
    map.set(LOCALE_STORAGE_KEY, "invalid-locale");
    expect(loadLocalePreference(memStorage, { language: "en-US" })).toBe("en");

    // Throwing storage degrades gracefully without crashing
    const throwingStorage: Pick<Storage, "getItem" | "setItem"> = {
      getItem: () => {
        throw new Error("SecurityError");
      },
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
    };
    expect(() => saveLocalePreference("zh-CN", throwingStorage)).not.toThrow();
    expect(loadLocalePreference(throwingStorage, { language: "zh-CN" })).toBe("zh-CN");
  });

  it("syncs <html lang> cleanly", () => {
    const fakeDoc = { documentElement: { lang: "en" } as HTMLElement };
    applyLocaleToDocument("zh-CN", fakeDoc);
    expect(fakeDoc.documentElement.lang).toBe("zh-CN");
    applyLocaleToDocument("en", fakeDoc);
    expect(fakeDoc.documentElement.lang).toBe("en");
  });
});

describe("i18n relative time formatting & Provider fallback", () => {
  it("formats compact and verbose relative times in both en and zh-CN", () => {
    const nowMs = 1_700_000_000_000;
    const nowSec = Math.floor(nowMs / 1000);

    expect(formatRelativeTimeCompact(nowSec - 10, "en", nowMs)).toBe("now");
    expect(formatRelativeTimeCompact(nowSec - 10, "zh-CN", nowMs)).toBe("刚刚");
    expect(formatRelativeTimeCompact(nowSec - 300, "en", nowMs)).toBe("5m");
    expect(formatRelativeTimeCompact(nowSec - 300, "zh-CN", nowMs)).toBe("5分钟前");
    expect(formatRelativeTimeCompact(nowSec - 7200, "en", nowMs)).toBe("2h");
    expect(formatRelativeTimeCompact(nowSec - 7200, "zh-CN", nowMs)).toBe("2小时前");
    expect(formatRelativeTimeCompact(nowSec - 172800, "en", nowMs)).toBe("2d");
    expect(formatRelativeTimeCompact(nowSec - 172800, "zh-CN", nowMs)).toBe("2天前");
    expect(formatRelativeTimeCompact(nowSec - 60 * 86400, "en", nowMs)).toBe("2mo");
    expect(formatRelativeTimeCompact(nowSec - 60 * 86400, "zh-CN", nowMs)).toBe("2个月前");

    expect(formatRelativeTimeVerbose(nowSec - 10, "en", nowMs)).toBe("just now");
    expect(formatRelativeTimeVerbose(nowSec - 10, "zh-CN", nowMs)).toBe("刚刚");
    expect(formatRelativeTimeVerbose(nowSec - 600, "en", nowMs)).toBe("10m ago");
    expect(formatRelativeTimeVerbose(nowSec - 600, "zh-CN", nowMs)).toBe("10 分钟前");
    expect(formatRelativeTimeVerbose(nowSec - 7200, "en", nowMs)).toBe("2h ago");
    expect(formatRelativeTimeVerbose(nowSec - 7200, "zh-CN", nowMs)).toBe("2 小时前");
    expect(formatRelativeTimeVerbose(nowSec - 172800, "en", nowMs)).toBe("2d ago");
    expect(formatRelativeTimeVerbose(nowSec - 172800, "zh-CN", nowMs)).toBe("2 天前");
    expect(formatRelativeTimeVerbose(0, "zh-CN", nowMs)).toBe("—");
  });

  it("defaults cleanly to en without I18nProvider and renders zh-CN inside I18nProvider", () => {
    function SampleConsumer() {
      const { t, locale } = useTranslation();
      return React.createElement(
        "div",
        { "data-locale": locale },
        `${t("nav.coworkers")} | ${t("workrooms.group.needsBoss")} | ${t("feed.banner.acknowledge")}`
      );
    }

    const fallbackHtml = renderToStaticMarkup(React.createElement(SampleConsumer));
    expect(fallbackHtml).toContain('data-locale="en"');
    expect(fallbackHtml).toContain("Coworkers | Needs Boss | Acknowledge");

    const zhHtml = renderToStaticMarkup(
      React.createElement(
        I18nProvider,
        { initialLocale: "zh-CN" },
        React.createElement(SampleConsumer)
      )
    );
    expect(zhHtml).toContain('data-locale="zh-CN"');
    expect(zhHtml).toContain("AI 同事 | 待拍板 | 已阅");
  });

  it("synchronizes locale cleanly on cross-tab storage events and ignores unrelated keys", () => {
    expect(
      resolveLocaleFromStorageEvent(
        { key: "other.key", newValue: "zh-CN" },
        null,
        { language: "en-US" }
      )
    ).toBeNull();
    expect(
      resolveLocaleFromStorageEvent(
        { key: LOCALE_STORAGE_KEY, newValue: "zh-CN" },
        null,
        { language: "en-US" }
      )
    ).toBe("zh-CN");
    expect(
      resolveLocaleFromStorageEvent(
        { key: LOCALE_STORAGE_KEY, newValue: "en" },
        null,
        { language: "zh-CN" }
      )
    ).toBe("en");
    // Storage clear (key === null) or malformed value falls back to browser detection
    expect(
      resolveLocaleFromStorageEvent(
        { key: null, newValue: null },
        null,
        { language: "zh-CN" }
      )
    ).toBe("zh-CN");
    expect(
      resolveLocaleFromStorageEvent(
        { key: LOCALE_STORAGE_KEY, newValue: "__proto__" },
        null,
        { language: "en-US" }
      )
    ).toBe("en");
  });
});

describe("i18n component switchers & zh-CN rendering boundary", () => {
  const fakeClient = {
    subscribeEvent: () => () => {},
    rpc: async () => ({ payload: {} }),
  } as unknown as HydraClient;
  const fakeVault = {
    isUnlocked: () => true,
  } as unknown as VaultKeyManager;

  it("renders LoginView and AppearanceSection language switchers with exact testids", () => {
    const loginZh = renderToStaticMarkup(
      React.createElement(
        I18nProvider,
        { initialLocale: "zh-CN" },
        React.createElement(LoginView, {
          client: fakeClient,
          onLoggedIn: () => {},
        })
      )
    );
    expect(loginZh).toContain('data-testid="login-locale-toggle"');
    expect(loginZh).toContain("登录");
    expect(loginZh).toContain("Hydra");

    const appearanceZh = renderToStaticMarkup(
      React.createElement(
        I18nProvider,
        { initialLocale: "zh-CN" },
        React.createElement(ThemeProvider, null, React.createElement(AppearanceSection))
      )
    );
    expect(appearanceZh).toContain('data-testid="locale-selector"');
    expect(appearanceZh).toContain('data-testid="locale-option-en"');
    expect(appearanceZh).toContain('data-testid="locale-option-zh-CN"');
    expect(appearanceZh).toContain("界面语言");
    expect(appearanceZh).toContain("简体中文");
  });

  it("renders DesktopWorkbench header locale toggle and translates shell chrome without modifying user names", () => {
    const html = renderToStaticMarkup(
      React.createElement(
        I18nProvider,
        { initialLocale: "zh-CN" },
        React.createElement(DesktopWorkbench, {
          client: fakeClient,
          vault: fakeVault,
          machines: [
            {
              machine_id: "m-mac",
              name: "MacBook-Pro-Custom",
              online: true,
              mode: "control",
              os: "darwin",
              arch: "arm64",
              last_seen_at: 1700000000,
            },
          ],
          sessions: [],
          actionableCount: 0,
          selectedMachineId: "m-mac",
          expandedProjectIds: {},
          unlocked: true,
          bannerErr: "",
          onDismissBannerErr: () => {},
          onSelectMachine: () => {},
          onToggleExpandProject: () => {},
          onTogglePin: () => {},
          onToggleMode: () => {},
          onOpenAddMachine: () => {},
          onOpenNewSession: () => {},
          onToggleUnlock: () => {},
          onRequestUnlock: () => {},
          onLogout: () => {},
          onSessionChanged: () => {},
          tasksNeedsYouCount: 0,
          tasksNeedsYouByMachine: {},
          onTasksNeedsYouCountChange: () => {},
        })
      )
    );
    expect(html).toContain('data-testid="header-locale-toggle"');
    expect(html).toContain("新建会话");
    expect(html).toContain("AI 同事");
    expect(html).toContain("任务流");
    expect(html).toContain("工作区");
    expect(html).toContain('aria-label="主工作台标签页"');
    expect(html).not.toContain('aria-label="primary 工作台标签页"');
    // User-defined machine name & brand remain untouched
    expect(html).toContain("MacBook-Pro-Custom");
    expect(html).toContain("Hydra");
  });

  it("renders Workrooms & RoomFeedPanel with frozen zh-CN product glossary while keeping user data verbatim", () => {
    const room: WorkroomSummary = {
      id: "rm-1",
      title: "Release-v2-Custom-Room",
      goal: "Ship release without regressions",
      status: "paused",
      pause_reason: "owner_paused",
      needs_owner_attention: true,
      lead_coworker_id: "xqc",
      autonomous_turns_since_owner: 3,
      max_autonomous_turns: 20,
      soft_escalate_turns: 10,
      message_count: 1,
      created_at: 1700000000,
      updated_at: 1700000000,
      workspaces: [],
      members: [
        {
          room_id: "rm-1",
          coworker_id: "xqc",
          scope_root: "",
          display_name: "XQC-Lead-Custom",
          status: "idle",
          last_read_msg_id: 1,
          unread_count: 0,
          consecutive_failures: 0,
          joined_at: 1700000000,
          last_active_at: 1700000000,
        },
      ],
    };
    const msg: WorkroomMessage = {
      id: 1,
      room_id: "rm-1",
      kind: "escalation",
      sender_type: "coworker",
      sender_id: "xqc",
      recipients: ["@owner"],
      body_md: "User-authored escalation body stays English verbatim.",
      created_at: 1700000000,
    };

    const railHtml = renderToStaticMarkup(
      React.createElement(
        I18nProvider,
        { initialLocale: "zh-CN" },
        React.createElement(WorkroomsListRail, {
          workrooms: [room],
          groupedWorkrooms: groupWorkroomsByAttention([room]),
          selectedWorkroomId: "rm-1",
          writesDisabled: false,
          onSelectWorkroom: () => {},
          onNewWorkroom: () => {},
        })
      )
    );
    expect(railHtml).toContain("协作室 (1)");
    expect(railHtml).toContain("待拍板");
    expect(railHtml).toContain("负责人：XQC-Lead-Custom");
    expect(railHtml).toContain("Release-v2-Custom-Room");
    expect(railHtml).toContain("XQC-Lead-Custom（空闲）");
    expect(railHtml).not.toContain("（idle）");

    // Verify member status helper preserves EN raw tokens & localizes zh-CN (prototype-safe)
    expect(formatWorkroomMemberStatus("idle", "en")).toBe("idle");
    expect(formatWorkroomMemberStatus("waiting_input", "en")).toBe("waiting_input");
    expect(formatWorkroomMemberStatus("idle", "zh-CN")).toBe("空闲");
    expect(formatWorkroomMemberStatus("running", "zh-CN")).toBe("运行中");
    expect(formatWorkroomMemberStatus("waiting_input", "zh-CN")).toBe("等待确认");
    expect(formatWorkroomMemberStatus("error", "zh-CN")).toBe("异常");
    expect(formatWorkroomMemberStatus("toString", "zh-CN")).toBe("toString");

    const rightRailZh = renderToStaticMarkup(
      React.createElement(
        I18nProvider,
        { initialLocale: "zh-CN" },
        React.createElement(WorkroomRightRail, {
          client: fakeClient,
          vault: fakeVault,
          machineId: "m-1",
          workroom: room,
          messages: [msg],
          availableCoworkers: [],
          onInspectMember: () => {},
          onRequestUnlock: () => {},
        })
      )
    );
    expect(rightRailZh).toContain("@xqc · 空闲");
    expect(rightRailZh).toContain('title="状态：空闲"');
    expect(rightRailZh).not.toContain("@xqc · idle");

    const rightRailEn = renderToStaticMarkup(
      React.createElement(WorkroomRightRail, {
        client: fakeClient,
        vault: fakeVault,
        machineId: "m-1",
        workroom: room,
        messages: [msg],
        availableCoworkers: [],
        onInspectMember: () => {},
        onRequestUnlock: () => {},
      })
    );
    expect(rightRailEn).toContain("@xqc · idle");
    expect(rightRailEn).toContain('title="Status: idle"');

    const feedHtml = renderToStaticMarkup(
      React.createElement(
        I18nProvider,
        { initialLocale: "zh-CN" },
        React.createElement(RoomFeedPanel, {
          client: fakeClient,
          vault: fakeVault,
          machineId: "m-1",
          workroom: room,
          messages: [msg],
          onRequestUnlock: () => {},
        })
      )
    );
    expect(feedHtml).toContain("已阅");
    expect(feedHtml).toContain("继续协作");
    expect(feedHtml).toContain("负责人 → 你");
    expect(feedHtml).toContain("User-authored escalation body stays English verbatim.");
    expect(feedHtml).toContain("XQC-Lead-Custom");
  });
});
