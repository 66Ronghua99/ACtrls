import type { MessageKey } from "../en/index.js";
import { ZH_CN_COMMON } from "./common.js";
import { ZH_CN_AUTH } from "./auth.js";
import { ZH_CN_WORKSPACE } from "./workspace.js";
import { ZH_CN_CHAT } from "./chat.js";
import { ZH_CN_COWORKERS } from "./coworkers.js";

export const ZH_CN_MESSAGES = {
  ...ZH_CN_COMMON,
  ...ZH_CN_AUTH,
  ...ZH_CN_WORKSPACE,
  ...ZH_CN_CHAT,
  ...ZH_CN_COWORKERS,
} satisfies Record<MessageKey, string>;
