// Settle on change: editing a marked control submits its form immediately,
// without a 保存 button and without a full page reload.
//
// A form marked data-settle carries radio choices whose every change is a
// decision (the channel trigger mode, the plugin access mode, the data/send
// scope switch). On change this script transitions the form exactly as the
// previous 保存 button did: it dispatches the same submit event, so the same
// listeners run in the same order — plugins.js refuses a scope widening with a
// confirm first, save.js fetches the POST last and swaps the live regions, and
// the host still redirects 303 with ?msg=/ ?err=. Only the trigger changes: a
// change instead of a click on 保存. Nothing about the request body, the CSRF
// field, the endpoint or the audit record differs from the buttoned form.
//
// save.js intercepts every accepted submission by calling preventDefault before
// the fetch, so a submitted event reports defaultPrevented even on success. The
// reliable "was it refused" signal is aria-busy: save.js marks the form
// busy synchronously when it takes over, and only a cancellation (the confirm
// declined) leaves it unmarked. A refused submission never reached save.js, so
// the control is rolled back to the value the host is known to hold and the
// switch never lies about server state. The last settled value of each radio
// group is remembered (seeded from the rendered DOM), so the rollback target is
// the actually-saved value, not the pre-change guess.
//
// Every settled change that save.js accepted offers a short undo window on the
// toast (D9): clicking 撤销 re-posts the previous value through the same
// submit chain — the audit records the change and the revert exactly as two
// deliberate edits would, and no endpoint or body is introduced. The undo
// window belongs here, not in save.js; this script owns the settle semantics
// and only borrows the toast for the button.
//
// The scope switch draws two same-named radios inside a <span class="switch">:
// a <label> would bind only its first descendant and make the second value
// unreachable by mouse, so the radios are unlabelled and clicking the track
// flips the checked radio here; keyboard changes arrive through the change
// event below, which doubles as the fallback when a real label is present (the
// segmented mode controls).
(function () {
  "use strict";

  var settled = {};
  // The value each group had before its latest accepted change. save.js reports
  // the outcome asynchronously (relaybot:save), so the "before" of the change
  // has to be recorded here synchronously, in the dispatch, and only then can
  // the undo handler know what reverting means.
  var previousValue = {};

  function groupKey(form, radio) {
    // The action URL is unique per form and the name is unique within it, so
    // the pair is a stable identity for one radio group across saves.
    return form.getAttribute("action") + "|" + radio.name;
  }

  function groupRadios(form, name) {
    return form.querySelectorAll('input[type="radio"][name="' + name + '"]');
  }

  // currentValue returns the checked value of a radio group, or "" when none.
  function currentValue(radios) {
    for (var i = 0; i < radios.length; i++) {
      if (radios[i].checked) {
        return radios[i].value;
      }
    }
    return "";
  }

  // flipAndSubmit moves a radio group from before to after, then dispatches the
  // form's submit event through the same listener chain the 保存 button used.
  // A refused submission (a declined confirm) reverts the flip, so the control
  // keeps showing what the host holds. To distinguish "save.js took over the
  // accepted submission" from "a listener cancelled it", it checks aria-busy:
  // save.js sets it synchronously on takeover, and a cancellation never set it.
  // The returned value is the group's after the call.
  function flipAndSubmit(form, radios, before, after) {
    Array.prototype.forEach.call(radios, function (radio) {
      radio.checked = radio.value === after;
    });
    var submit = new Event("submit", { bubbles: true, cancelable: true });
    form.dispatchEvent(submit);
    if (submit.defaultPrevented && !form.hasAttribute("aria-busy")) {
      Array.prototype.forEach.call(radios, function (radio) {
        radio.checked = radio.value === before;
      });
      // A refused case change has no host state to undo, and the undo window a
      // previous change opened is already stale — clicking it now would revert
      // to a value this refusal never touched. save.js never runs for a refused
      // submission, so nothing else reports the outcome: say it plainly and
      // drop the stale button (relaybotToast replaces the toast content,
      // which also removes any attached undo action).
      if (window.relaybotToast) {
        window.relaybotToast("已取消，未更改");
      }
      return before;
    }
    return after;
  }

  // submitSettled announces a change to one radio group exactly as the 保存
  // button used to: it flips the checked radio, dispatches the form's submit
  // event, and on a refused submission reverts the flip. It records the group's
  // previous value so the undo window can re-posts it later.
  function submitSettled(form, name, nextValue) {
    var radios = groupRadios(form, name);
    if (!radios.length) {
      return nextValue;
    }
    var key = groupKey(form, radios[0]);
    var prior = settled[key];
    if (prior === nextValue) {
      return prior;
    }
    previousValue[key] = prior;
    settled[key] = flipAndSubmit(form, radios, prior, nextValue);
    return settled[key];
  }

  // ---- undo window (D9) -----------------------------------------------------
  //
  // save.js reports each save result as a relaybot:save event carrying the form
  // and the outcome. An accepted settle on a data-settle form opens a short
  // window on the toast: the host now holds the new value, and the "撤销"
  // button restores the previous one by re-posting it — the same endpoint,
  // the same body shape, a second audit line that says the value was changed
  // back. This is exactly what two deliberate edits would record, never a
  // server-side rollback.
  document.addEventListener("relaybot:save", function (event) {
    var detail = event.detail;
    if (!detail || !detail.ok) {
      return;
    }
    var form = detail.form;
    if (!(form instanceof HTMLFormElement) || !form.hasAttribute("data-settle")) {
      return;
    }
    var input = form.querySelector('input[type="radio"]:checked');
    if (!input) {
      return;
    }
    var key = groupKey(form, input);
    // Only a change that actually moved the value has something to undo; the
    // "previous" of that change is the value recorded at dispatch time.
    var undoValue = previousValue[key];
    if (undoValue === undefined || undoValue === input.value) {
      return;
    }
    var radios = groupRadios(form, input.name);
    var sessionKey = key;
    window.relaybotToastAttach("撤销", function () {
      var current = settled[sessionKey];
      var toastNode = document.querySelector("[data-toast]");
      if (toastNode) {
        toastNode.classList.remove("show");
      }
      // Re-commit the previous value through the very same chain: the confirm
      // still guards the scope form, save.js still posts and swaps. If that
      // commit is refused (widening again needs an OK) the flip is undone and
      // the host's value stands.
      var reverted = flipAndSubmit(form, radios, current, undoValue);
      settled[sessionKey] = reverted;
      previousValue[sessionKey] = current;
    });
  });

  // The scope switch's track is a plain span, so a mouse click on it flips the
  // checked radio by hand. The track sits inside .switch-scope next to its two
  // radios; flipping one radio off leaves the other visibly off (the cross),
  // and flipping it on visually turns the switch on, so the interaction is the
  // four-state shapes the rest of the panel uses.
  document.addEventListener("click", function (event) {
    var track = event.target.closest ? event.target.closest(".switch-track") : null;
    if (!track) {
      return;
    }
    var scope = track.closest ? track.closest(".switch-scope") : null;
    if (!scope) {
      return;
    }
    var form = scope.closest ? scope.closest("form") : null;
    if (!(form instanceof HTMLFormElement) || !form.hasAttribute("data-settle")) {
      return;
    }
    var radios = scope.querySelectorAll('input[type="radio"]');
    if (radios.length !== 2) {
      return;
    }
    var checked = currentValue(radios);
    // The two values toggle; the radio group owns the state, the track only
    // forwards the click.
    var next = null;
    Array.prototype.forEach.call(radios, function (radio) {
      if (radio.value !== checked) {
        next = radio;
      }
    });
    if (!next) {
      return;
    }
    next.focus({ preventScroll: true });
    submitSettled(form, radios[0].name, next.value);
  });

  // A genuine change event — a label, or a keyboard action on a focused radio —
  // submits through the same path, so both mouse and keyboard settle.
  document.addEventListener("change", function (event) {
    var input = event.target;
    if (!(input instanceof HTMLInputElement) || input.type !== "radio") {
      return;
    }
    var form = input.form;
    if (!(form instanceof HTMLFormElement) || !form.hasAttribute("data-settle")) {
      return;
    }
    // A redundant change (the value did not move) needs no submission.
    var key = groupKey(form, input);
    if (settled[key] === input.value) {
      return;
    }
    submitSettled(form, input.name, input.value);
  });

  // Seed the settled map from the server-rendered HTML so the first rollback
  // always has a value the host is known to hold. Deferred scripts run after
  // the document is parsed, so the forms are already in the DOM.
  Array.prototype.forEach.call(document.querySelectorAll("form[data-settle]"), function (form) {
    Array.prototype.forEach.call(form.querySelectorAll('input[type="radio"]'), function (radio) {
      var key = groupKey(form, radio);
      if (settled[key] === undefined && radio.checked) {
        settled[key] = radio.value;
      }
    });
  });
})();