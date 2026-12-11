/**
 * Markdown → safe HTML.
 *
 * One renderer for every read-only view (document preview, history snapshots),
 * so what a snapshot looks like is exactly what the document will look like
 * after restoring it.
 */

import DOMPurify from "dompurify";
import { marked, type TokenizerAndRendererExtension } from "marked";
import { splitLinkTarget } from "./domain/graph/nodeLink";

function escapeAttribute(value: string): string {
  return value
    .replaceAll("&", "&amp;")
    .replaceAll('"', "&quot;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;");
}

/**
 * `[[project/node-id|label]]` becomes an anchor the app handles itself. It is
 * not a URL: the href stays empty so nothing navigates away, and the target
 * travels in data attributes for the click handler.
 */
const nodeLinkExtension: TokenizerAndRendererExtension = {
  name: "nodeLink",
  level: "inline",
  start(source: string) {
    return source.indexOf("[[");
  },
  tokenizer(source: string) {
    const match = /^\[\[([^\]|\n]+?)(?:\|([^\]\n]*))?\]\]/.exec(source);
    if (!match) return undefined;
    const { project, nodeId } = splitLinkTarget(match[1]);
    if (!nodeId) return undefined;
    return {
      type: "nodeLink",
      raw: match[0],
      project,
      nodeId,
      label: (match[2] ?? "").trim() || nodeId,
    };
  },
  renderer(token) {
    const link = token as unknown as {
      project: string;
      nodeId: string;
      label: string;
    };
    const target = link.project ? `${link.project}/${link.nodeId}` : link.nodeId;
    return (
      `<a class="node-link" href="#" data-node-link="${escapeAttribute(target)}"` +
      ` data-node-link-project="${escapeAttribute(link.project)}"` +
      ` data-node-link-node="${escapeAttribute(link.nodeId)}">` +
      `${escapeAttribute(link.label)}</a>`
    );
  },
};

marked.use({ extensions: [nodeLinkExtension] });

export interface SanitizeOptions {
  /**
   * false turns remote images into plain links, so rendering fetches nothing
   * from another host. Copilot answers use it: text a prompt injection steers
   * could otherwise carry workspace data out in an image URL, with no click.
   */
  remoteMedia?: boolean;
}

/**
 * True when loading `src` as an image fetches nothing from another host.
 * Judged on the URL the browser will actually load, never on how the text
 * starts: the URL parser reads "\" as "/" and drops tabs and newlines, so
 * "/\evil.example/x" and "/<tab>/evil.example/x" both go to evil.example.
 * The page's own address is the base the browser uses too (CSP base-uri
 * 'none' rules out a <base>). The page's own origin covers relative paths
 * and a blob: URL this page made; a data: image is inline bytes.
 */
function staysOnThisHub(src: string): boolean {
  let url: URL;
  try {
    url = new URL(src, window.location.href);
  } catch {
    return false;
  }
  if (url.protocol === "data:") return /^image\//i.test(url.pathname);
  return url.origin === window.location.origin;
}

/** Shared HTML cleaning: also used to preview an HTML subpage. */
export function sanitizeHTML(html: string, options: SanitizeOptions = {}): string {
  const sanitized = DOMPurify.sanitize(html, {
    USE_PROFILES: { html: true },
    ADD_ATTR: ["data-node-link", "data-node-link-project", "data-node-link-node"],
    FORBID_TAGS: [
      "style", "iframe", "object", "embed", "form", "input", "button", "textarea", "select",
      // Media beyond <img> only adds more remote-fetch attributes.
      "video", "audio", "source", "track", "picture",
      // An <area> is a link the new-tab rule below never sees, and an open
      // <dialog> floats over the page.
      "map", "area", "dialog",
    ],
    // A table's background is fetched with no click, like an image.
    FORBID_ATTR: ["srcdoc", "srcset", "poster", "background"],
  });
  const document = new DOMParser().parseFromString(sanitized, "text/html");
  for (const element of document.body.querySelectorAll<HTMLElement>("[style]")) {
    const style = element.getAttribute("style")?.trim() ?? "";
    if (element.tagName !== "SPAN" || !/^color:\s*#[0-9a-f]{6}\s*;?$/i.test(style)) {
      element.removeAttribute("style");
    }
  }
  if (options.remoteMedia === false) {
    for (const image of document.body.querySelectorAll("img")) {
      const src = image.getAttribute("src") ?? "";
      if (staysOnThisHub(src)) continue;
      const link = document.createElement("a");
      link.textContent = image.getAttribute("alt") || src;
      if (/^https?:/i.test(src)) link.href = src;
      image.replaceWith(link);
    }
  }
  for (const anchor of document.body.querySelectorAll<HTMLAnchorElement>("a")) {
    anchor.rel = "noopener noreferrer";
    // A link in untrusted text must not replace the app's own tab (a look-alike
    // sign-in page, unsaved work lost). Node links stay in-app and are no URL:
    // "#", as the renderer writes them, whatever the text said.
    if (anchor.hasAttribute("data-node-link")) {
      anchor.setAttribute("href", "#");
    } else if (anchor.getAttribute("href")) {
      anchor.target = "_blank";
    }
  }
  // The app's own class names would let text pose as its dialogs
  // (.confirm-backdrop covers the whole window). Only the classes the
  // renderer writes stay: node-link on node links, language-* on code.
  for (const element of document.body.querySelectorAll("[class]")) {
    const kept = Array.from(element.classList).filter((name) =>
      element.hasAttribute("data-node-link")
        ? name === "node-link"
        : element.tagName === "CODE" && name.startsWith("language-"),
    );
    if (kept.length > 0) element.setAttribute("class", kept.join(" "));
    else element.removeAttribute("class");
  }
  return document.body.innerHTML;
}

export function renderMarkdown(source: string, options?: SanitizeOptions): string {
  return sanitizeHTML(marked.parse(source, { async: false }) as string, options);
}
