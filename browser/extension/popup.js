"use strict";
const api = globalThis.browser || chrome;
const element = id => document.getElementById(id);
const kind = element("kind"), preview = element("preview"), peer = element("peer");
const send = element("send"), result = element("result");
const content = {link: "", text: ""};

function review() {
  preview.value = content[kind.value];
  result.textContent = "";
  send.disabled = !preview.value || !/^[A-Za-z0-9_-]{1,128}$/.test(peer.value);
}

async function prepare() {
  try {
    const [tab] = await api.tabs.query({active: true, currentWindow: true});
    const url = new URL(tab.url);
    if (!["http:", "https:"].includes(url.protocol) || url.username || url.password)
      throw new Error();
    content.link = url.href;
    try {
      const [selection] = await api.scripting.executeScript({
        target: {tabId: tab.id},
        func: () => {
          const value = window.getSelection()?.toString() || "";
          return value.trim() && new TextEncoder().encode(value).length <= 65536 ? value : "";
        }
      });
      content.text = selection.result || "";
    } catch { /* Restricted tabs may still share the URL. */ }
    kind.options[1].disabled = !content.text;
    kind.disabled = false;
    review();
  } catch {
    result.textContent = "Open an HTTP or HTTPS page first.";
  }
}

kind.onchange = peer.oninput = review;
send.onclick = async () => {
  send.disabled = peer.disabled = kind.disabled = true;
  result.textContent = "Waiting for recipient… Keep this popup open.";
  try {
    const reply = await api.runtime.sendNativeMessage("io.github.bropines.tailshare", {
      peer: peer.value, kind: kind.value, value: content[kind.value], confirmed: true
    });
    result.textContent = ({
      sent: "Delivered.", rejected: "Declined.", untrusted: "Pair this device in TailShare first.",
      timeout: "Timed out.", invalid: "Check the content and peer ID."
    })[reply.status] || "Delivery failed. Check TailShare and the peer ID.";
  } catch {
    result.textContent = "Host unavailable. Check the native messaging installation.";
  }
  peer.disabled = kind.disabled = false;
  send.disabled = false;
};
prepare();
