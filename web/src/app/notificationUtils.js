// This is a separate file since the other utils import `config.js`, which depends on `window`
// and cannot be used in the service worker

import fromMarkdown from "mdast-util-from-markdown";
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

const HTML_TAG = /<\/?[A-Za-z][A-Za-z0-9-]*(?:\s[^<>]*)?\/?>/g;

// Joins block-level nodes, keeping at most one blank line between them
const blocksToText = (nodes) => {
  let text = "";
  let previous;
  nodes.forEach((node) => {
    const block = markdownNodeToText(node);
    if (!block) return;
    if (previous) {
      text += "\n".repeat(Math.min(2, Math.max(1, node.position.start.line - previous.position.end.line)));
    }
    text += block;
    previous = node;
  });
  return text;
};

const markdownNodeToText = (node) => {
  switch (node.type) {
    case "root":
    case "blockquote":
    case "listItem":
      return blocksToText(node.children);
    case "list":
      // Numbers carry meaning, bullets do not
      return node.children.map((item, i) => `${node.ordered ? `${(node.start ?? 1) + i}. ` : ""}${markdownNodeToText(item)}`).join("\n");
    case "code":
      // "``` some text" without a closing fence parses as an empty block with "some text" as its language
      return node.value || [node.lang, node.meta].filter(Boolean).join(" ");
    case "html":
      return node.value.replace(HTML_TAG, "").trim();
    case "image":
    case "imageReference":
      return node.alt || "";
    case "break":
      return "\n";
    case "definition":
    case "thematicBreak":
      return "";
    default:
      return node.value ?? node.children?.map(markdownNodeToText).join("") ?? "";
  }
};

// Turns Markdown into plain text for OS notifications, which cannot render it. Only applied to
// notifications (not in-app), and only when the message is marked text/markdown. This uses the
// same parser as the in-app view (see MarkdownContent.jsx), so literal characters that the app
// shows are never removed.
export const stripMarkdown = (text) => {
  if (!text) return "";
  try {
    // A message that is all syntax (e.g. "---") is better shown as is than as an empty notification
    return markdownNodeToText(fromMarkdown(text)) || text;
  } catch (e) {
    console.warn("[notificationUtils] Unable to parse Markdown, showing the message as is", e);
    return text;
  }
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
