// Message rows: expand the stored mention list, reply-to reference and the
// complete quoted message.
//
// The host stores mentions and quotes as JSON on each row and renders them into
// data attributes. This script parses them and writes the result with
// textContent only: a quoted message is untrusted adapter content, so it is
// never inserted as markup, and a quoted media item is shown as a blob id or a
// URL reference, never as inline bytes.
(function () {
  "use strict";

  function parse(text) {
    if (!text || !text.trim()) {
      return null;
    }
    try {
      return JSON.parse(text);
    } catch (error) {
      return null;
    }
  }

  function el(tag, className, text) {
    var node = document.createElement(tag);
    if (className) {
      node.className = className;
    }
    if (text !== undefined && text !== null) {
      node.textContent = text;
    }
    return node;
  }

  // The stored JSON is written by the host. Depending on which shape the host
  // marshalled, a field may carry the wire key (name, blobId, segments) or the
  // Go field name (Name, BlobID, Segments); accept both so a row never renders
  // as "unknown" just because of the key spelling.
  function field(source, lower, upper) {
    if (!source || typeof source !== "object") {
      return undefined;
    }
    var value = source[lower];
    if (value === undefined || value === null || value === "") {
      var alternate = source[upper];
      if (alternate !== undefined && alternate !== null && alternate !== "") {
        value = alternate;
      }
    }
    return value;
  }

  function actorName(actor) {
    if (!actor || typeof actor !== "object") {
      return "";
    }
    return field(actor, "name", "Name") || field(actor, "id", "ID") || "";
  }

  function actorID(actor) {
    return actor && typeof actor === "object" ? field(actor, "id", "ID") || "" : "";
  }

  // mediaReference describes a quoted media item without embedding anything.
  // Only a blob id the host already serves, or an http(s) URL, is shown; any
  // other source is a placeholder.
  function mediaReference(media) {
    if (!media || typeof media !== "object") {
      return null;
    }
    var parts = [];
    var name = field(media, "name", "Name");
    var mime = field(media, "mime", "MIME");
    if (name) {
      parts.push(String(name));
    }
    if (mime) {
      parts.push(String(mime));
    }
    var rawBlob = field(media, "blobId", "BlobID");
    var blob = typeof rawBlob === "string" && /^blob_[0-9a-f]{32}$/.test(rawBlob) ? rawBlob : "";
    var rawURL = field(media, "url", "URL");
    var url = "";
    if (!blob && typeof rawURL === "string" && /^https?:\/\//i.test(rawURL)) {
      url = rawURL;
    }
    if (blob) {
      parts.push("blob " + blob);
    } else if (url) {
      parts.push(url);
    } else {
      parts.push("（媒体引用不可用）");
    }
    return { text: parts.join(" · "), blob: blob, url: url };
  }

  function appendSegmentText(container, segments) {
    (segments || []).forEach(function (segment) {
      if (!segment || typeof segment !== "object") {
        return;
      }
      var text = field(segment, "text", "Text");
      if (text) {
        container.appendChild(document.createTextNode(String(text)));
        return;
      }
      var media = mediaReference(field(segment, "media", "Media"));
      if (!media) {
        return;
      }
      var item = el("span", "quote-media", "[" + (field(segment, "type", "Type") || "media") + "] " + media.text);
      container.appendChild(document.createTextNode(" "));
      container.appendChild(item);
    });
  }

  function renderMentions(host, mentions) {
    if (!Array.isArray(mentions) || !mentions.length) {
      return;
    }
    var line = el("div", "message-meta");
    line.appendChild(el("span", "muted", "被 @："));
    mentions.forEach(function (actor, index) {
      if (index) {
        line.appendChild(document.createTextNode("、"));
      }
      var name = actorName(actor);
      var id = actorID(actor);
      line.appendChild(el("span", null, name || "未知成员"));
      if (id && id !== name) {
        line.appendChild(el("span", "muted mono", " " + id));
      }
    });
    host.appendChild(line);
  }

  function renderReplyTo(host, replyTo) {
    if (!replyTo) {
      return;
    }
    var line = el("div", "message-meta");
    line.appendChild(el("span", "muted", "回复："));
    line.appendChild(el("span", "mono", String(replyTo)));
    host.appendChild(line);
  }

  function renderQuote(host, quote, fallbackSender, fallbackText) {
    if (!quote || typeof quote !== "object") {
      if (!fallbackText && !fallbackSender) {
        return;
      }
      // Rows written before quote_json existed only kept sender and text.
      var legacy = el("div", "quote-block");
      legacy.appendChild(document.createTextNode((fallbackSender ? fallbackSender + "：" : "") + (fallbackText || "")));
      host.appendChild(legacy);
      return;
    }
    var block = el("div", "quote-block");
    var head = el("div", "quote-head");
    head.appendChild(el("span", "muted", "引用 "));
    var sender = actorName(field(quote, "sender", "Sender"));
    var senderID = actorID(field(quote, "sender", "Sender"));
    if (sender || senderID) {
      head.appendChild(el("strong", null, sender || senderID));
      if (senderID && senderID !== sender) {
        head.appendChild(el("span", "muted mono", " " + senderID));
      }
    } else {
      head.appendChild(el("span", "muted", "未知发送者"));
    }
    var ref = field(quote, "ref", "Ref");
    var refID = ref && typeof ref === "object" ? field(ref, "id", "ID") : "";
    if (refID) {
      head.appendChild(el("span", "muted mono", " · " + refID));
    }
    block.appendChild(head);

    var body = el("div", "quote-body");
    var segments = field(quote, "segments", "Segments");
    if (!Array.isArray(segments)) {
      segments = [];
    }
    var quoteText = field(quote, "text", "Text");
    if (segments.length) {
      appendSegmentText(body, segments);
    } else if (quoteText) {
      body.appendChild(document.createTextNode(String(quoteText)));
    } else {
      body.appendChild(el("span", "muted", "（引用内容为空）"));
    }
    block.appendChild(body);
    host.appendChild(block);
  }

  Array.prototype.forEach.call(document.querySelectorAll("[data-message-extra]"), function (host) {
    renderMentions(host, parse(host.getAttribute("data-mentions")));
    renderReplyTo(host, host.getAttribute("data-reply-to"));
    renderQuote(host, parse(host.getAttribute("data-quote")),
      host.getAttribute("data-quote-sender"), host.getAttribute("data-quote-text"));
  });
})();
