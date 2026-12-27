// This is a separate file since the other utils import `config.js`, which depends on `window`
// and cannot be used in the service worker

import emojisMapped from "./emojisMapped";
import { ACTION_HTTP, ACTION_VIEW } from "./actions";

const toEmojis = (tags) => {
  if (!tags) return [];
  return tags.filter((tag) => tag in emojisMapped).map((tag) => emojisMapped[tag]);
};

export const formatTitle = (m) => {
  const emojiList = toEmojis(m.tags);
  if (emojiList.length > 0) {
    return `${emojiList.join(" ")} ${m.title}`;
  }
  return m.title;
};

const formatTitleWithDefault = (m, fallback) => {
  if (m.title) {
    return formatTitle(m);
  }
  return fallback;
};

export const formatMessage = (m) => {
  if (m.title) {
    return m.message || "";
  }
  const emojiList = toEmojis(m.tags);
  if (emojiList.length > 0) {
    return `${emojiList.join(" ")} ${m.message || ""}`;
  }
  return m.message || "";
};

export const imageRegex = /\.(png|jpe?g|gif|webp)$/i;
export const isImage = (attachment) => {
  if (!attachment) return false;

  // if there's a type, only take that into account
  if (attachment.type) {
    return attachment.type.startsWith("image/");
  }

  // otherwise, check the extension
  return attachment.name?.match(imageRegex) || attachment.url?.match(imageRegex);
};

export const icon = "/static/images/ntfy.png";
export const badge = "/static/images/ntfy-mask.svg";

// Only http(s) icon URLs are honored, mirroring the server-side X-Icon validation;
// anything else (data:, javascript:, relative, malformed) falls back to the default icon.
export const validMessageIcon = (url) => {
  if (!url || typeof url !== "string") return false;
  try {
    const { protocol } = new URL(url);
    return protocol === "http:" || protocol === "https:";
  } catch {
    return false;
  }
};

// Strips Markdown syntax for OS notifications, which cannot render it. Only applied to
// notifications (not in-app), and only when the message is marked text/markdown, so
// plain-text bodies with literal *, _ or # pass through untouched. Code spans and
// fenced blocks are protected verbatim via placeholders.
export const stripMarkdown = (text) => {
  if (!text) return "";
  // Pick a marker that does not occur in the input, so literal private-use characters
  // in a notification can never be mistaken for one of our placeholders.
  let marker = "\uE000";
  while (text.includes(marker)) marker += "\uE000";
  const protectedChunks = [];
  const protect = (chunk) => {
    const token = `${marker}${protectedChunks.length}${marker}`;
    protectedChunks.push(chunk);
    return token;
  };
  const out = text
    // Fenced code blocks: keep the code, drop the fence and language line
    .replace(/```[^\n]*\n([\s\S]*?)```/g, (_, code) => protect(code.replace(/\n$/, "")))
    // Inline code spans; they must not swallow the placeholder of a fenced block
    .replace(/`(?!`)([^`\uE000]+)`/g, (_, code) => protect(code))
    // Images: keep the alt text
    .replace(/!\[([^\]]*)\]\((?:[^()]|\([^()]*\))*\)/g, "$1")
    // Links: keep the link text; autolinks keep the URL
    .replace(/\[([^\]]+)\]\((?:[^()]|\([^()]*\))*\)/g, "$1")
    .replace(/\[([^\]]+)\]\[[^\]]*\]/g, "$1")
    .replace(/<((?:https?|ftp):\/\/[^>\s]+)>/g, "$1")
    // Bold/italic/strikethrough: as in Markdown, a marker next to whitespace does not open or
    // close emphasis, and underscores inside words (file_name, a__b__c) are literal
    .replace(/\*\*\*(?!\s)([^*]*[^*\s])\*\*\*/g, "$1")
    .replace(/(^|[^\p{L}\p{N}_])___(?!\s)([^_]*[^_\s])___(?![\p{L}\p{N}_])/gu, "$1$2")
    .replace(/\*\*(?!\s)([^*]*[^*\s])\*\*/g, "$1")
    .replace(/(^|[^\p{L}\p{N}_])__(?!\s)([^_]*[^_\s])__(?![\p{L}\p{N}_])/gu, "$1$2")
    .replace(/~~(?!\s)([^~]*[^~\s])~~/g, "$1")
    .replace(/(^|[\s(])\*(?![\s*])([^*\n]*[^*\s])\*/g, "$1$2")
    .replace(/(^|[\s(])_(?![\s_])([^_\n]*[^_\s])_(?![\p{L}\p{N}_])/gu, "$1$2")
    // Block-level: headers, blockquotes, list markers, horizontal rules, HTML tags
    .replace(/^#{1,6}\s+/gm, "")
    .replace(/^>\s?/gm, "")
    .replace(/^[\s]*([-*+]|\d+[.)])\s+/gm, "")
    .replace(/^\s*([-*_]{3,}|\*{3,})\s*$/gm, "")
    // Only strip things that actually look like tags, so literal text such as "x < 5 > y" survives
    .replace(/<\/?[A-Za-z][A-Za-z0-9-]*(?:\s[^>]*)?\/?>/g, "");
  return out
    .split(marker)
    .map((part, i) => (i % 2 === 1 ? (protectedChunks[Number(part)] ?? "") : part))
    .join("");
};

const notificationBody = (m) => {
  const body = formatMessage(m);
  return m.content_type === "text/markdown" ? stripMarkdown(body) : body;
};

/**
 * Computes a unique notification tag scoped by baseUrl, topic, and sequence ID.
 * This ensures notifications from different topics with the same sequence ID don't collide.
 */
export const notificationTag = (baseUrl, topic, sequenceId) => `${baseUrl}/${topic}/${sequenceId}`;

export const toNotificationParams = ({ message, defaultTitle, topicRoute, baseUrl, topic }) => {
  const image = isImage(message.attachment) ? message.attachment.url : undefined;
  const notificationIcon = validMessageIcon(message.icon) ? message.icon : icon;
  const sequenceId = message.sequence_id || message.id;
  const tag = notificationTag(baseUrl, topic, sequenceId);
  const subscriptionId = `${baseUrl}/${topic}`;

  // https://developer.mozilla.org/en-US/docs/Web/API/Notifications_API
  return [
    formatTitleWithDefault(message, defaultTitle),
    {
      body: notificationBody(message),
      badge,
      icon: notificationIcon,
      image,
      timestamp: message.time * 1000,
      tag, // Scoped by baseUrl/topic/sequenceId to avoid cross-topic collisions
      renotify: true,
      silent: false,
      // This is used by the notification onclick event
      data: {
        subscriptionId,
        message,
        topicRoute,
      },
      actions: message.actions
        ?.filter(({ action }) => action === ACTION_VIEW || action === ACTION_HTTP)
        .map(({ label }) => ({
          action: label,
          title: label,
        })),
    },
  ];
};

export const messageWithSequenceId = (message) => {
  if (message.sequenceId) {
    return message;
  }
  return { ...message, sequenceId: message.sequence_id || message.id };
};
