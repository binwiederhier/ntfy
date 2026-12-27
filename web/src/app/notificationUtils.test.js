import { describe, expect, it } from "vitest";
import emojisMapped from "./emojisMapped";
import {
  formatTitle,
  formatMessage,
  isImage,
  notificationTag,
  toNotificationParams,
  messageWithSequenceId,
  icon,
  validMessageIcon,
  stripMarkdown,
} from "./notificationUtils";

// Pick a real alias/emoji pair so we don't hardcode a specific glyph that could change upstream.
const [emojiAlias, emojiChar] = Object.entries(emojisMapped)[0];

describe("formatTitle", () => {
  it("returns the bare title when there are no emoji tags", () => {
    expect(formatTitle({ title: "Hello", tags: ["not-an-emoji"] })).toBe("Hello");
    expect(formatTitle({ title: "Hello" })).toBe("Hello");
  });

  it("prepends mapped emoji for emoji tags", () => {
    expect(formatTitle({ title: "Hello", tags: [emojiAlias] })).toBe(`${emojiChar} Hello`);
  });
});

describe("formatMessage", () => {
  it("returns the message untouched when the notification has a title", () => {
    expect(formatMessage({ title: "T", message: "Body", tags: [emojiAlias] })).toBe("Body");
  });

  it("prepends emoji to the message when there is no title", () => {
    expect(formatMessage({ message: "Body", tags: [emojiAlias] })).toBe(`${emojiChar} Body`);
  });

  it("falls back to an empty string when message is missing", () => {
    expect(formatMessage({})).toBe("");
  });
});

describe("isImage", () => {
  it("trusts an explicit image MIME type", () => {
    expect(isImage({ type: "image/png", name: "whatever.txt" })).toBe(true);
    expect(isImage({ type: "application/pdf", name: "x.png" })).toBe(false);
  });

  it("falls back to the file extension when there is no type", () => {
    expect(isImage({ name: "photo.JPEG" })).toBeTruthy();
    expect(isImage({ url: "https://ntfy.sh/file/x.webp" })).toBeTruthy();
    expect(isImage({ name: "notes.txt" })).toBeFalsy();
  });

  it("returns false for a missing attachment", () => {
    expect(isImage(undefined)).toBe(false);
  });
});

describe("notificationTag", () => {
  it("scopes the tag by baseUrl, topic and sequence id", () => {
    expect(notificationTag("https://ntfy.sh", "mytopic", 42)).toBe("https://ntfy.sh/mytopic/42");
  });
});

describe("toNotificationParams", () => {
  const baseMessage = {
    id: "msg-1",
    time: 1700000000,
    title: "Title",
    message: "Body",
    actions: [
      { action: "view", label: "Open" },
      { action: "http", label: "Send" },
      { action: "broadcast", label: "Cast" },
    ],
  };

  it("builds the [title, options] tuple consumed by the Notifications API", () => {
    const [title, options] = toNotificationParams({
      message: baseMessage,
      defaultTitle: "fallback",
      topicRoute: "/mytopic",
      baseUrl: "https://ntfy.sh",
      topic: "mytopic",
    });

    expect(title).toBe("Title");
    expect(options.body).toBe("Body");
    expect(options.tag).toBe("https://ntfy.sh/mytopic/msg-1");
    expect(options.timestamp).toBe(baseMessage.time * 1000);
    expect(options.data.subscriptionId).toBe("https://ntfy.sh/mytopic");
    expect(options.data.topicRoute).toBe("/mytopic");
  });

  it("keeps only view/http actions and maps them to {action,title}", () => {
    const [, options] = toNotificationParams({
      message: baseMessage,
      defaultTitle: "fallback",
      topicRoute: "/mytopic",
      baseUrl: "https://ntfy.sh",
      topic: "mytopic",
    });
    expect(options.actions).toEqual([
      { action: "Open", title: "Open" },
      { action: "Send", title: "Send" },
    ]);
  });

  it("uses the default title when the message has none", () => {
    const [title] = toNotificationParams({
      message: { id: "x", time: 1, message: "Body" },
      defaultTitle: "fallback",
      topicRoute: "/mytopic",
      baseUrl: "https://ntfy.sh",
      topic: "mytopic",
    });
    expect(title).toBe("fallback");
  });

  it("prefers sequence_id over id for the notification tag", () => {
    const [, options] = toNotificationParams({
      message: { ...baseMessage, sequence_id: 99 },
      defaultTitle: "fallback",
      topicRoute: "/mytopic",
      baseUrl: "https://ntfy.sh",
      topic: "mytopic",
    });
    expect(options.tag).toBe("https://ntfy.sh/mytopic/99");
  });

  it.each(["https://example.com/icon.png", "http://example.com/icon.png"])("uses a valid message icon (%s)", (messageIcon) => {
    const [, options] = toNotificationParams({
      message: { ...baseMessage, icon: messageIcon },
      defaultTitle: "fallback",
      topicRoute: "/mytopic",
      baseUrl: "https://ntfy.sh",
      topic: "mytopic",
    });
    expect(options.icon).toBe(messageIcon);
  });

  it.each([undefined, "", "data:image/png;base64,AAAA", "javascript" + ":alert(1)", "/relative/icon.png", "not a url"])(
    "falls back to the default icon for invalid message icon (%s)",
    (messageIcon) => {
      const [, options] = toNotificationParams({
        message: { ...baseMessage, icon: messageIcon },
        defaultTitle: "fallback",
        topicRoute: "/mytopic",
        baseUrl: "https://ntfy.sh",
        topic: "mytopic",
      });
      expect(options.icon).toBe(icon);
    },
  );

  it("validates message icons like the server (http/https only)", () => {
    expect(validMessageIcon("https://example.com/i.png")).toBe(true);
    expect(validMessageIcon("http://example.com/i.png")).toBe(true);
    expect(validMessageIcon("ftp://example.com/i.png")).toBe(false);
    expect(validMessageIcon("blob:https://example.com/123")).toBe(false);
    expect(validMessageIcon(42)).toBe(false);
    expect(validMessageIcon(undefined)).toBe(false);
  });

  it("strips markdown from the notification body only for markdown messages", () => {
    const [, mdOptions] = toNotificationParams({
      message: { ...baseMessage, message: "**bold** and [link](https://example.com)", content_type: "text/markdown" },
      defaultTitle: "fallback",
      topicRoute: "/mytopic",
      baseUrl: "https://ntfy.sh",
      topic: "mytopic",
    });
    expect(mdOptions.body).toBe("bold and link");

    const [, plainOptions] = toNotificationParams({
      message: { ...baseMessage, message: "**bold** and [link](https://example.com)" },
      defaultTitle: "fallback",
      topicRoute: "/mytopic",
      baseUrl: "https://ntfy.sh",
      topic: "mytopic",
    });
    expect(plainOptions.body).toBe("**bold** and [link](https://example.com)");
  });
});

describe("stripMarkdown", () => {
  it.each([
    ["**bold** text", "bold text"],
    ["__bold__ text", "bold text"],
    ["*italic* text", "italic text"],
    ["_italic_ text", "italic text"],
    ["***both*** text", "both text"],
    ["a `code` span", "a code span"],
    ["see [the docs](https://example.com/docs)", "see the docs"],
    ["see [the docs][ref]\n\n[ref]: https://example.com", "see the docs"],
    ["visit <https://example.com> now", "visit https://example.com now"],
    ["![screenshot](https://example.com/s.png) after", "screenshot after"],
    ["# Heading\nbody", "Heading\nbody"],
    ["> quoted\nnext", "quoted\nnext"],
    ["- one\n- two", "one\ntwo"],
    ["1. first\n2. second", "1. first\n2. second"],
    ["before\n\n---\n\nafter", "before\n\nafter"],
    ["a <b>bold</b> word", "a bold word"],
    ["run `npm **test**` now", "run npm **test** now"],
  ])("strips %j", (input, expected) => {
    expect(stripMarkdown(input)).toBe(expected);
  });

  // Text that the in-app view shows as written must survive
  it.each([
    "matrix[i][j] = 0",
    "[ERROR][db] connection refused",
    "if i<n && j>0 then stop",
    "sort <data | uniq >out.txt",
    "We first shipped this in\n1999. It still works",
    "-_-",
    "---",
    "~~not strikethrough without GFM~~",
    "Disk ~~~ 91% full on db1",
    "see [the docs][ref]",
  ])("does not change %j", (input) => {
    expect(stripMarkdown(input)).toBe(input);
  });

  it.each([
    ["Error: ```timeout``` on host1\nRetrying ```3``` times", "Error: timeout on host1\nRetrying 3 times"],
    ["[WARN](retry 3 of 5) upload", "[WARN](retry 3 of 5) upload"],
    ["    - old line\n    + new line", "- old line\n+ new line"],
    ["``` disk full", "disk full"],
    ["see ![screenshot][1] now\n\n[1]: https://example.com/a.png", "see screenshot now"],
    ["free space now\n~~~ end", "free space now\nend"],
    ["a &amp; b &copy;", "a & b \u00a9"],
    ["<div>\nkept\n</div>", "kept"],
  ])("converts %j", (input, expected) => {
    expect(stripMarkdown(input)).toBe(expected);
  });

  it("keeps fenced code verbatim and drops the fence/language", () => {
    expect(stripMarkdown("before\n```js\nconst x = **not bold**;\n```\nafter")).toBe("before\nconst x = **not bold**;\nafter");
  });

  it("leaves plain text with literal markers untouched", () => {
    expect(stripMarkdown("2 * 3 = 6")).toBe("2 * 3 = 6");
    expect(stripMarkdown("file_name_test")).toBe("file_name_test");
    expect(stripMarkdown("a is not closed")).toBe("a is not closed");
    expect(stripMarkdown("no constructs here")).toBe("no constructs here");
  });

  it.each(["cp *.log *.txt", "2 * 3 * 4 = 24", "2 ** 3 ** 4", "_id and user_id", "https://x.io/a__b__c"])(
    "keeps literal characters in %j",
    (input) => {
      expect(stripMarkdown(input)).toBe(input);
    },
  );

  it("does not lose a fenced block that sits between stray backticks", () => {
    expect(stripMarkdown("use ` to quote:\n```\nrm -rf build\n```\nthen press ` again")).toBe(
      "use ` to quote:\nrm -rf build\nthen press ` again",
    );
  });

  it("leaves literal private-use characters intact", () => {
    expect(stripMarkdown("\uE0000\uE001 here")).toBe("\uE0000\uE001 here");
    expect(stripMarkdown("before `code` \uE0000\uE001 after")).toBe("before code \uE0000\uE001 after");
  });

  it("keeps angle-bracket text that is not an HTML tag", () => {
    expect(stripMarkdown("x < 5 > y")).toBe("x < 5 > y");
    expect(stripMarkdown("a <b>bold</b> word")).toBe("a bold word");
  });

  it("handles nested parentheses in link destinations", () => {
    expect(stripMarkdown("[link](https://a.com/(x)) end")).toBe("link end");
    expect(stripMarkdown("![img](https://a.com/(x)) end")).toBe("img end");
  });

  it("returns an empty string for empty input", () => {
    expect(stripMarkdown("")).toBe("");
    expect(stripMarkdown(undefined)).toBe("");
  });
});

describe("messageWithSequenceId", () => {
  it("derives sequenceId from sequence_id when absent", () => {
    expect(messageWithSequenceId({ id: "a", sequence_id: 7 }).sequenceId).toBe(7);
  });

  it("falls back to id when sequence_id is missing", () => {
    expect(messageWithSequenceId({ id: "a" }).sequenceId).toBe("a");
  });

  it("returns the message unchanged when sequenceId already set", () => {
    const m = { id: "a", sequenceId: 1 };
    expect(messageWithSequenceId(m)).toBe(m);
  });
});
