import type { EmbedDescriptor } from "@shared/editor/embeds";
import { getMatchingEmbed } from "@shared/editor/lib/embeds";
import embeds from "@shared/editor/embeds";
import fetch, { chromeUserAgent } from "./fetch";
import { Second } from "@shared/utils/time";

/**
 * Result of an embed check operation.
 */
export interface EmbedCheckResult {
  /** Whether the URL can be embedded in an iframe. */
  embeddable: boolean;
  /** The reason why the URL cannot be embedded, if applicable. */
  reason?:
    | "x-frame-options"
    | "csp-frame-ancestors"
    | "no-match"
    | "coep"
    | "http-error"
    | "error"
    | "timeout";
}

/**
 * Parses X-Frame-Options header and determines if embedding is allowed.
 *
 * @param value The X-Frame-Options header value.
 * @returns true if embedding is blocked, false otherwise.
 */
function isBlockedByXFrameOptions(value: string | null): boolean {
  if (!value) {
    return false;
  }

  // Repeated headers are joined with commas.
  return value.split(",").some((option) => {
    const normalized = option.toUpperCase().trim();

    // DENY - Cannot be embedded anywhere
    // SAMEORIGIN - Can only be embedded on same origin (blocks us)
    // ALLOW-FROM - Deprecated but treat as blocked
    return (
      normalized === "DENY" ||
      normalized === "SAMEORIGIN" ||
      normalized.startsWith("ALLOW-FROM")
    );
  });
}

/**
 * Parses Content-Security-Policy header and checks if frame-ancestors blocks embedding.
 *
 * @param value The Content-Security-Policy header value.
 * @returns true if embedding is blocked, false otherwise.
 */
function isBlockedByCSP(value: string | null): boolean {
  if (!value) {
    return false;
  }

  // Repeated headers are joined with commas, and each policy is enforced.
  return value.split(",").some((policy) => {
    // Only the first frame-ancestors directive in a policy is honored.
    const directive = policy
      .split(";")
      .map((d) => d.trim().split(/\s+/))
      .find((parts) => parts[0]?.toLowerCase() === "frame-ancestors");
    if (!directive) {
      return false;
    }

    const sources = directive.slice(1);

    // 'none' - Cannot be embedded anywhere
    if (sources.length === 1 && sources[0] === "'none'") {
      return true;
    }

    // 'self' only - Same origin only (blocks us)
    if (sources.length === 1 && sources[0] === "'self'") {
      return true;
    }

    // If there are specific origins listed (not * or 'self'), we're probably not in the list
    // Allow if * is present anywhere in the list
    if (sources.includes("*")) {
      return false;
    }

    // If specific origins are listed without *, treat as blocked (we're probably not in the list)
    return (
      sources.length > 0 &&
      !sources.every((s) => s === "'self'" || s === "'none'")
    );
  });
}

/**
 * Checks Cross-Origin-Embedder-Policy header for embedding restrictions.
 *
 * @param value The Cross-Origin-Embedder-Policy header value.
 * @returns true if embedding is blocked, false otherwise.
 */
function isBlockedByCOEP(value: string | null): boolean {
  if (!value) {
    return false;
  }

  const normalized = value.toLowerCase().trim();

  // unsafe-none means no restrictions, anything else blocks cross-origin embedding
  return normalized !== "unsafe-none";
}

/**
 * Checks if a URL can be embedded in an iframe by verifying:
 * 1. The URL matches a known embed pattern
 * 2. The URL's response headers don't block iframe embedding
 *
 * @param url The URL to check for embeddability.
 * @returns a promise resolving to the embed check result.
 */
export async function checkEmbeddability(
  url: string
): Promise<EmbedCheckResult> {
  const match = getMatchingEmbed(embeds, url);
  if (!match) {
    return { embeddable: false, reason: "no-match" };
  }

  if (match.embed.title !== "Embed") {
    // Known safe embed type
    return { embeddable: true };
  }

  // Make GET request to check headers (HEAD is unreliable for many servers)
  try {
    const controller = new AbortController();
    const timeoutId = setTimeout(() => controller.abort(), Second.ms * 3);

    const response = await fetch(url, {
      method: "GET",
      signal: controller.signal,
      redirect: "follow",
      headers: {
        "User-Agent": chromeUserAgent,
      },
    });

    clearTimeout(timeoutId);

    // Get headers then immediately close the connection - we don't need the body
    const status = response.status;
    const xFrameOptions = response.headers.get("x-frame-options");
    const csp = response.headers.get("content-security-policy");
    const coep = response.headers.get("cross-origin-embedder-policy");
    controller.abort();

    // Check for HTTP errors - if the server rejects the request, embedding won't work
    if (status >= 400) {
      return { embeddable: false, reason: "http-error" };
    }

    // Check X-Frame-Options header
    if (isBlockedByXFrameOptions(xFrameOptions)) {
      return { embeddable: false, reason: "x-frame-options" };
    }

    // Check Content-Security-Policy for frame-ancestors
    if (isBlockedByCSP(csp)) {
      return { embeddable: false, reason: "csp-frame-ancestors" };
    }

    // Check Cross-Origin-Embedder-Policy
    if (isBlockedByCOEP(coep)) {
      return { embeddable: false, reason: "coep" };
    }

    return { embeddable: true };
  } catch {
    // On timeout or network error, be optimistic and allow embedding
    return { embeddable: true, reason: "timeout" };
  }
}

/**
 * Checks if a URL matches any of the embed patterns.
 *
 * @param url - The URL to check.
 * @param embedDescriptors - The list of embed descriptors to check against.
 * @returns True if the URL matches an embed pattern with `matchOnInput` enabled.
 */
function isEmbedUrl(url: string, embedDescriptors: EmbedDescriptor[]): boolean {
  for (const embed of embedDescriptors) {
    if (!embed.matchOnInput) {
      continue;
    }
    if (embed.matcher(url)) {
      return true;
    }
  }
  return false;
}

/**
 * A regex pattern that matches URLs at the beginning of a line or as standalone content.
 * Matches http:// and https:// URLs.
 */
const bareUrlPattern = /^(https?:\/\/[^\s]+)$/;

/**
 * Converts bare URLs in markdown text to the embed-friendly link format `[url](url)`.
 * This allows the markdown parser to recognize them as embeds when they match
 * supported embed patterns (YouTube, Vimeo, etc.).
 *
 * Only URLs that match a known embed pattern with `matchOnInput` enabled will be converted.
 * URLs inside fenced or indented code blocks are code and are left as they are.
 *
 * @param text - The markdown text to process.
 * @param embedDescriptors - Optional custom list of embed descriptors. Defaults to built-in embeds.
 * @returns The processed text with bare embed URLs converted to link format.
 *
 * @example
 * // Input:
 * "Check out this video:\n\nhttps://www.youtube.com/watch?v=dQw4w9WgXcQ\n\nPretty cool!"
 *
 * // Output:
 * "Check out this video:\n\n[https://www.youtube.com/watch?v=dQw4w9WgXcQ](https://www.youtube.com/watch?v=dQw4w9WgXcQ)\n\nPretty cool!"
 */
export function convertBareUrlsToEmbedMarkdown(
  text: string,
  embedDescriptors: EmbedDescriptor[] = embeds
): string {
  const lines = text.split("\n");
  const inCode = codeBlockLines(lines);

  return lines
    .map((line, index) => {
      if (inCode[index]) {
        return line;
      }

      const trimmed = line.trim();

      // Check if the line is a bare URL
      const match = trimmed.match(bareUrlPattern);
      if (!match) {
        return line;
      }

      const url = match[1];

      // Only convert if the URL matches a known embed pattern
      if (isEmbedUrl(url, embedDescriptors)) {
        // Preserve leading whitespace from the original line
        const leadingWhitespace = line.match(/^(\s*)/)?.[1] ?? "";
        return `${leadingWhitespace}[${url}](${url})`;
      }

      return line;
    })
    .join("\n");
}

/** Matches the opening line of a fenced code block: its fence and info string. */
const codeFencePattern = /^(`{3,}|~{3,})([\s\S]*)$/;

/** Matches the marker of a list item at the start of a line. */
const listItemPattern = /^([-+*]|\d{1,9}[.)])(\s|$)/;

/** Matches a thematic break: three or more *, - or _ characters, which may be spaced. */
const thematicBreakPattern =
  /^(?:(?:\*[ \t]*){3,}|(?:-[ \t]*){3,}|(?:_[ \t]*){3,})$/;

/** Matches the underline of a setext heading. */
const setextUnderlinePattern = /^(?:=+|-+)$/;

/** Matches the start of an ATX heading. */
const headingPattern = /^#{1,6}(?:[ \t]|$)/;

/** A fenced code block that is open. */
interface OpenFence {
  /** The fence that opened the block. */
  marker: string;
  /** The content indentation of the list item that holds the block, or 0. */
  indent: number;
}

/**
 * Returns the indentation of a line in columns, with tabs stopping at
 * multiples of 4 as in CommonMark, and the line without it.
 *
 * @param line - the line to measure.
 * @returns the indentation width and the rest of the line.
 */
function splitIndent(line: string): { width: number; rest: string } {
  let width = 0;
  let i = 0;
  for (; i < line.length; i++) {
    if (line[i] === " ") {
      width++;
    } else if (line[i] === "\t") {
      width += 4 - (width % 4);
    } else {
      break;
    }
  }
  return { width, rest: line.slice(i) };
}

/**
 * Returns the fence of a line that opens a fenced code block.
 *
 * @param line - the line without its indentation and trailing whitespace.
 * @returns the fence, or undefined when the line opens no code block.
 */
function openingFence(line: string): string | undefined {
  const match = line.match(codeFencePattern);

  // The info string of a backtick fence can not contain backticks.
  if (!match || (match[1][0] === "`" && match[2].includes("`"))) {
    return undefined;
  }
  return match[1];
}

/**
 * Returns the marker of a line that starts a list item. After a paragraph
 * line, an empty item or an ordered one that does not start at 1 continues
 * the paragraph instead.
 *
 * @param line - the line without its indentation and trailing whitespace.
 * @param paragraphOpen - whether the line follows a paragraph line.
 * @returns the marker, or undefined when the line starts no list item.
 */
function listItemMarker(
  line: string,
  paragraphOpen: boolean
): string | undefined {
  const marker = line.match(listItemPattern)?.[1];
  if (!marker || !paragraphOpen) {
    return marker;
  }
  if (line.length === marker.length) {
    return undefined;
  }
  return /^\d/.test(marker) && Number(marker.slice(0, -1)) !== 1
    ? undefined
    : marker;
}

/**
 * Finds the lines of markdown text that are inside code blocks, as
 * CommonMark parses them: fenced code blocks, including their fences, and
 * indented code blocks, at the top level or in list items. Lines in
 * blockquotes start with ">", so they are never bare URLs and are not
 * followed.
 *
 * @param lines - the lines of the markdown text.
 * @returns for each line, whether it is part of a code block.
 */
function codeBlockLines(lines: string[]): boolean[] {
  const result = lines.map(() => false);

  // The content indentation of each open list item, the innermost last.
  const listIndents: number[] = [];
  let fence: OpenFence | undefined;

  // Whether no paragraph is open, so that an indented line starts code.
  let canStartCode = true;

  // Whether the previous line was a list item without content.
  let emptyItem = false;

  lines.forEach((line, i) => {
    const { width, rest } = splitIndent(line);
    const trimmed = rest.trimEnd();
    const blank = trimmed === "";

    // A line indented less than the list item that holds a fence ends both.
    if (fence && (blank || width >= fence.indent)) {
      // A closing fence has at least as many of the same character as the
      // opening one, and nothing else, indented less than 4 columns.
      if (
        width - fence.indent < 4 &&
        trimmed.length >= fence.marker.length &&
        trimmed === fence.marker[0].repeat(trimmed.length)
      ) {
        fence = undefined;
      }
      result[i] = true;
      canStartCode = true;
      return;
    }
    fence = undefined;

    if (blank) {
      // A list item can begin with at most one blank line.
      if (emptyItem) {
        listIndents.pop();
      }
      emptyItem = false;
      canStartCode = true;
      return;
    }
    emptyItem = false;

    const marker = openingFence(trimmed);
    const item = listItemMarker(trimmed, !canStartCode);
    const thematicBreak = thematicBreakPattern.test(trimmed);
    const heading = headingPattern.test(trimmed);

    // A line that continues no paragraph, or starts a block, closes the
    // list items it is not indented into.
    if (
      canStartCode ||
      marker ||
      item ||
      thematicBreak ||
      heading ||
      trimmed.startsWith(">")
    ) {
      while (
        listIndents.length &&
        width < listIndents[listIndents.length - 1]
      ) {
        listIndents.pop();
      }
    }
    const indent = listIndents.length ? listIndents[listIndents.length - 1] : 0;

    // Indented 4 columns into its list item, a line is code, unless it
    // continues a paragraph.
    if (width - indent >= 4) {
      result[i] = canStartCode;
      return;
    }

    if (marker) {
      fence = { marker, indent };
      result[i] = true;
      canStartCode = true;
    } else if (
      thematicBreak ||
      (!canStartCode && width >= indent && setextUnderlinePattern.test(trimmed))
    ) {
      canStartCode = true;
    } else if (item) {
      const after = splitIndent(trimmed.slice(item.length));
      const spaces =
        after.width === 0 || after.width > 4 || after.rest === ""
          ? 1
          : after.width;
      const itemIndent = width + item.length + spaces;
      listIndents.push(itemIndent);

      // A list item can start with a fenced code block.
      const itemFence = after.width <= 4 ? openingFence(after.rest) : undefined;
      if (itemFence) {
        fence = { marker: itemFence, indent: itemIndent };
        result[i] = true;
      }
      emptyItem = after.rest === "";
      canStartCode = emptyItem || !!itemFence;
    } else {
      canStartCode = heading;
    }
  });

  return result;
}
