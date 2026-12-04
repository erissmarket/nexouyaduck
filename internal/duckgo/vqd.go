// Package duckgo 生成 DuckDuckGo AI Chat 的 X-Vqd-Hash-1 头 (JSA 挑战响应).
package duckgo

import (
	"crypto/sha256"
	"nexouyaduck/httpclient/bogdanfinn"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/dop251/goja"
)

const (
	defaultVQDStack  = "Error\nat l (https://duck.ai/dist/duckai-dist/entry.duckai.c0a8c794abcbc8ee2d3c.js:2:1446307)\nat async https://duck.ai/dist/duckai-dist/entry.duckai.c0a8c794abcbc8ee2d3c.js:2:1294181"
	defaultVQDOrigin = "https://duck.ai"
)

// GenerateVQDHash 根据服务端返回的 X-Vqd-Hash-1 挑战值, 计算新的 hash 值.
func GenerateVQDHash(vqdHashRequest string) (string, error) {
	id := bogdanfinn.BrowserIdentity{
		Major:               bogdanfinn.ChromeMajor,
		UserAgent:           vqdUserAgent(),
		SecChUA:             bogdanfinn.ChromeSecChUA,
		SecChUAPlatform:     `"Windows"`,
		SecChUAMobile:       "?0",
		NavigatorPlatform:   "Win32",
		AcceptLanguage:      "en-US,en;q=0.9",
		HardwareConcurrency: 8,
		DeviceMemory:        8,
		ScreenWidth:         1920,
		ScreenHeight:        1080,
		AvailWidth:          1920,
		AvailHeight:         1040,
	}
	return GenerateVQDHashWithIdentity(vqdHashRequest, id, vqdStack())
}

// GenerateVQDHashWithIdentity solves the VQD JS challenge using the specific
// session's BrowserIdentity so HTTP headers and JS navigator/screen match 1:1.
func GenerateVQDHashWithIdentity(vqdHashRequest string, id bogdanfinn.BrowserIdentity, stack string) (string, error) {
	if vqdHashRequest == "" {
		return "", errors.New("empty vqd hash request")
	}

	decoded, err := base64.StdEncoding.DecodeString(vqdHashRequest)
	if err != nil {
		return "", fmt.Errorf("decode vqd hash request: %w", err)
	}
	jsCode := string(decoded)

	if stack == "" {
		stack = vqdStack()
	}
	if id.UserAgent == "" {
		id.UserAgent = vqdUserAgent()
	}
	if id.NavigatorPlatform == "" {
		id.NavigatorPlatform = "Win32"
	}
	if id.HardwareConcurrency <= 0 {
		id.HardwareConcurrency = 8
	}
	if id.DeviceMemory <= 0 {
		id.DeviceMemory = 8
	}
	if id.ScreenWidth <= 0 {
		id.ScreenWidth = 1920
		id.ScreenHeight = 1080
		id.AvailWidth = 1920
		id.AvailHeight = 1040
	}

	payload, err := executeVQDHashScriptWithIdentity(jsCode, id, stack)
	if err != nil {
		fallback := fmt.Sprintf("%s::%s::%s::%s",
			jsCode, err.Error(), stack, vqdOrigin())
		return base64.StdEncoding.EncodeToString([]byte(fallback)), nil
	}

	return base64.StdEncoding.EncodeToString([]byte(payload)), nil
}

func vqdUserAgent() string {
	if v := os.Getenv("X_USER_AGENT"); v != "" {
		return v
	}
	return UA
}

func vqdStack() string {
	if v := os.Getenv("X_VQD_STACK"); v != "" {
		return v
	}
	bundleStackMu.RLock()
	defer bundleStackMu.RUnlock()
	if bundleStack != "" {
		return bundleStack
	}
	return defaultVQDStack
}

func vqdOrigin() string {
	if v := os.Getenv("X_VQD_ORIGIN"); v != "" {
		return v
	}
	return defaultVQDOrigin
}

func executeVQDHashScript(jsCode string) (string, error) {
	id := bogdanfinn.BrowserIdentity{
		UserAgent:           vqdUserAgent(),
		NavigatorPlatform:   "Win32",
		HardwareConcurrency: 8,
		DeviceMemory:        8,
		ScreenWidth:         1920,
		ScreenHeight:        1080,
		AvailWidth:          1920,
		AvailHeight:         1040,
	}
	return executeVQDHashScriptWithIdentity(jsCode, id, vqdStack())
}

func executeVQDHashScriptWithIdentity(jsCode string, id bogdanfinn.BrowserIdentity, stack string) (string, error) {
	startMs := time.Now().UnixMilli()

	vm := goja.New()
	if err := installVQDHelpersWithIdentity(vm, id, stack); err != nil {
		return "", err
	}
	if _, err := vm.RunString(vqdBrowserPrelude); err != nil {
		return "", fmt.Errorf("initialize vqd browser mock: %w", err)
	}

	value, err := vm.RunString(jsCode)
	if err != nil {
		return "", fmt.Errorf("execute vqd hash script: %s", jsErrorString(vm, err, nil))
	}

	if promise, ok := value.Export().(*goja.Promise); ok {
		switch promise.State() {
		case goja.PromiseStateFulfilled:
			value = promise.Result()
		case goja.PromiseStateRejected:
			return "", fmt.Errorf("vqd hash script rejected: %s", jsErrorString(vm, nil, promise.Result()))
		default:
			return "", errors.New("vqd hash script did not resolve")
		}
	}

	// Real browser iframe creation + SubtleCrypto SHA-256 takes ~11-36ms.
	// Never report 0ms or 1ms (which flags headless/non-browser execution).
	durationMs := time.Now().UnixMilli() - startMs
	if durationMs < 11 {
		durationMs += 11 + randInt63n(24)
	}
	if err := vm.Set("__vqd_result", value); err != nil {
		return "", fmt.Errorf("set __vqd_result: %w", err)
	}
	if err := vm.Set("__vqdDurationMs", fmt.Sprintf("%d", durationMs)); err != nil {
		return "", fmt.Errorf("set __vqdDurationMs: %w", err)
	}

	payload, err := vm.RunString(vqdResultMutationScript)
	if err != nil {
		return "", fmt.Errorf("encode vqd hash result: %s", jsErrorString(vm, err, nil))
	}
	if goja.IsUndefined(payload) || goja.IsNull(payload) {
		return "", errors.New("vqd hash script returned an empty result")
	}
	return payload.String(), nil
}

func installVQDHelpers(vm *goja.Runtime) error {
	id := bogdanfinn.BrowserIdentity{
		UserAgent:           vqdUserAgent(),
		NavigatorPlatform:   "Win32",
		HardwareConcurrency: 8,
		DeviceMemory:        8,
		ScreenWidth:         1920,
		ScreenHeight:        1080,
		AvailWidth:          1920,
		AvailHeight:         1040,
	}
	return installVQDHelpersWithIdentity(vm, id, vqdStack())
}

func installVQDHelpersWithIdentity(vm *goja.Runtime, id bogdanfinn.BrowserIdentity, stack string) error {
	helpers := map[string]interface{}{
		"__goUserAgent":           id.UserAgent,
		"__goOrigin":              vqdOrigin(),
		"__goStack":               stack,
		"__goPlatform":            id.NavigatorPlatform,
		"__goHardwareConcurrency": id.HardwareConcurrency,
		"__goDeviceMemory":        id.DeviceMemory,
		"__goScreenW":             id.ScreenWidth,
		"__goScreenH":             id.ScreenHeight,
		"__goAvailW":              id.AvailWidth,
		"__goAvailH":              id.AvailHeight,
		"__goSha256Base64":        goSha256Base64,
		"__goBtoa":                func(v string) string { return base64.StdEncoding.EncodeToString([]byte(v)) },
		"__goAtob":                func(v string) (string, error) { b, err := base64.StdEncoding.DecodeString(v); return string(b), err },
	}
	for name, fn := range helpers {
		if err := vm.Set(name, fn); err != nil {
			return fmt.Errorf("install helper %s: %w", name, err)
		}
	}
	return nil
}

func goSha256Base64(value string) string {
	sum := sha256.Sum256([]byte(value))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func jsErrorString(vm *goja.Runtime, err error, value goja.Value) string {
	if err != nil {
		if exc, ok := err.(*goja.Exception); ok {
			return exc.String()
		}
		return err.Error()
	}
	if value == nil || goja.IsUndefined(value) || goja.IsNull(value) {
		return "<empty>"
	}
	obj := value.ToObject(vm)
	if s := obj.Get("stack"); !goja.IsUndefined(s) && !goja.IsNull(s) {
		return s.String()
	}
	if m := obj.Get("message"); !goja.IsUndefined(m) && !goja.IsNull(m) {
		return m.String()
	}
	return value.String()
}

const vqdResultMutationScript = `
(function () {
  if (!__vqd_result || typeof __vqd_result !== "object") {
    throw new Error("VQD hash script did not return an object");
  }
  if (!Array.isArray(__vqd_result.client_hashes)) {
    throw new Error("VQD hash script did not return client_hashes");
  }

  var hashed = __vqd_result.client_hashes.map(function (value) {
    return __goSha256Base64(String(value));
  });

  var meta = {};
  if (__vqd_result.meta && typeof __vqd_result.meta === "object") {
    for (var k in __vqd_result.meta) {
      if (Object.prototype.hasOwnProperty.call(__vqd_result.meta, k)) {
        meta[k] = __vqd_result.meta[k];
      }
    }
  }
  meta.origin = __goOrigin;
  meta.stack = __goStack;
  meta.duration = __vqdDurationMs;

  var result = {};
  for (var k in __vqd_result) {
    if (Object.prototype.hasOwnProperty.call(__vqd_result, k)) {
      if (k !== "client_hashes" && k !== "meta") {
        result[k] = __vqd_result[k];
      }
    }
  }
  result.client_hashes = hashed;
  result.meta = meta;

  return JSON.stringify(result);
})();
`

const vqdBrowserPrelude = `
(function () {
  "use strict";
  var userAgent__ = __goUserAgent;
  var platform__ = typeof __goPlatform === "string" && __goPlatform ? __goPlatform : "Win32";
  var hwCores__ = typeof __goHardwareConcurrency === "number" && __goHardwareConcurrency > 0 ? __goHardwareConcurrency : 8;
  var devMem__ = typeof __goDeviceMemory === "number" && __goDeviceMemory > 0 ? __goDeviceMemory : 8;
  var scrW__ = typeof __goScreenW === "number" && __goScreenW > 0 ? __goScreenW : 1920;
  var scrH__ = typeof __goScreenH === "number" && __goScreenH > 0 ? __goScreenH : 1080;
  var availW__ = typeof __goAvailW === "number" && __goAvailW > 0 ? __goAvailW : scrW__;
  var availH__ = typeof __goAvailH === "number" && __goAvailH > 0 ? __goAvailH : (scrH__ - 40);
  var pageStart__ = Date.now() - 1500 - Math.floor(Math.random() * 3000);

  // ===== TextEncoder =====
  function TextEncoder__() {}
  TextEncoder__.prototype.encode = function (value) {
    var text = String(value);
    var encoded = encodeURIComponent(text);
    var bytes = [];
    for (var i = 0; i < encoded.length; i++) {
      if (encoded[i] === "%") {
        bytes.push(parseInt(encoded.slice(i + 1, i + 3), 16));
        i += 2;
      } else {
        bytes.push(encoded.charCodeAt(i));
      }
    }
    return new Uint8Array(bytes);
  };

  // ===== Navigator =====
  var navigator__ = {
    userAgent: userAgent__,
    platform: platform__,
    language: "en-US",
    languages: ["en-US", "en"],
    cookieEnabled: true,
    onLine: true,
    hardwareConcurrency: hwCores__,
    maxTouchPoints: 0,
    vendor: "Google Inc.",
    vendorSub: "",
    productSub: "20030107",
    appCodeName: "Mozilla",
    appName: "Netscape",
    appVersion: userAgent__,
    product: "Gecko",
    doNotTrack: null,
    pdfViewerEnabled: true,
    mimeTypes: { length: 2, item: function () { return null; }, namedItem: function () { return null; } },
    plugins: { length: 5, item: function () { return null; }, namedItem: function () { return null; } },
    webdriver: false,
    deviceMemory: devMem__,
    javaEnabled: function () { return false; },
    getBattery: function () { return Promise.resolve({ level: 1, charging: true }); },
    permissions: { query: function () { return Promise.resolve({ state: "prompt" }); } },
    connection: { effectiveType: "4g", rtt: 50, downlink: 10, saveData: false },
  };

  // ===== DOM constructors =====
  function NodeList__(items) {
    var vals = items || [];
    for (var i = 0; i < vals.length; i++) this[i] = vals[i];
    this.length = vals.length;
  }
  NodeList__.prototype.item = function (i) { return this[i] || null; };
  NodeList__.prototype.forEach = function (fn) {
    for (var i = 0; i < this.length; i++) fn(this[i], i, this);
  };

  function Element__(tagName) {
    var name = String(tagName || "").toUpperCase();
    this.tagName = name;
    this.nodeType = 1;
    this.nodeName = name;
    this.children = [];
    this.parentNode = null;
    this.ownerDocument = null;
    this.attributes = {};
    this.innerHTML = "";
    this.textContent = "";
    this.srcdoc = "";
    this.src = "";
    this.style = {
      cssText: "",
      display: "inline-block",
      getPropertyValue: function (n) {
        return String(n).toLowerCase() === "display" ? this.display || "inline-block" : "";
      },
    };
    this.offsetWidth = 1;
    this.offsetHeight = 1;
    this.scrollHeight = 1;
    this.clientWidth = 1;
    this.clientHeight = 1;
  }
  Element__.prototype.constructor = Element__;
  Element__.prototype.appendChild = function (child) {
    child.parentNode = this;
    child.ownerDocument = this.ownerDocument;
    this.children.push(child);
    return child;
  };
  Element__.prototype.removeChild = function (child) {
    var idx = this.children.indexOf(child);
    if (idx >= 0) { this.children.splice(idx, 1); child.parentNode = null; }
    return child;
  };
  function matchesAttributeSelector__(el, selector) {
    var re = /^([a-z0-9_-]+|\*)\[([a-z0-9_-]+)=(["']?)([^"'\]]+)\3\]$/i;
    var m = selector.match(re);
    if (!m) return false;
    var tag = m[1].toLowerCase(), attr = m[2].toLowerCase(), val = m[4];
    if (tag !== "*" && el.tagName && el.tagName.toLowerCase() !== tag) return false;
    return el.getAttribute(attr) === val;
  }

  function collectMatching__(el, matchFn, results) {
    if (typeof el === "string") return;
    if (matchFn(el)) results.push(el);
    if (el.children && el.children.length > 0) {
      for (var i = 0; i < el.children.length; i++) {
        collectMatching__(el.children[i], matchFn, results);
      }
    }
  }

  Element__.prototype.querySelectorAll = function (selector) {
    selector = String(selector || "");
    if (selector === "#jsa" && this.ownerDocument && this.ownerDocument.__jsa__) {
      return new NodeList__([this.ownerDocument.__jsa__]);
    }
    var results = [];
    if (selector === "*") {
      collectMatching__(this, function () { return true; }, results);
      if (results[0] === this) results.shift();
    } else if (selector.indexOf("[") > 0 || selector.indexOf("[") === 0) {
      if (this.children && this.children.length > 0) {
        for (var i = 0; i < this.children.length; i++) {
          collectMatching__(this.children[i], function(el) {
            return matchesAttributeSelector__(el, selector);
          }, results);
        }
      }
    } else if (/^[a-z0-9_-]+$/i.test(selector)) {
      var tag = selector.toLowerCase();
      collectMatching__(this, function (el) { return el.tagName.toLowerCase() === tag; }, results);
      if (results[0] === this) results.shift();
    }
    return new NodeList__(results);
  };
  Element__.prototype.querySelector = function (selector) {
    var list = this.querySelectorAll(selector);
    return list.length > 0 ? list[0] : null;
  };
  Element__.prototype.getAttribute = function (name) {
    var key = String(name).toLowerCase();
    return Object.prototype.hasOwnProperty.call(this.attributes, key) ? this.attributes[key] : null;
  };
  Element__.prototype.setAttribute = function (name, value) {
    this.attributes[String(name).toLowerCase()] = String(value);
  };
  Element__.prototype.getBoundingClientRect = function () {
    return { width: 1, height: 1, top: 0, right: 1, bottom: 1, left: 0 };
  };
  Element__.prototype.addEventListener = function () {};
  Element__.prototype.removeEventListener = function () {};
  Element__.prototype.focus = function () {};
  Element__.prototype.blur = function () {};
  Element__.prototype.cloneNode = function () { return Object.create(this); };

  function HTMLElement__() { Element__.apply(this, arguments); }
  HTMLElement__.prototype = Object.create(Element__.prototype);
  HTMLElement__.prototype.constructor = HTMLElement__;

  function HTMLDivElement__() { HTMLElement__.apply(this, arguments); }
  HTMLDivElement__.prototype = Object.create(HTMLElement__.prototype);
  HTMLDivElement__.prototype.constructor = HTMLDivElement__;

  function HTMLIFrameElement__() { HTMLElement__.apply(this, arguments); }
  HTMLIFrameElement__.prototype = Object.create(HTMLElement__.prototype);
  HTMLIFrameElement__.prototype.constructor = HTMLIFrameElement__;

  function HTMLScriptElement__() { HTMLElement__.apply(this, arguments); }
  HTMLScriptElement__.prototype = Object.create(HTMLElement__.prototype);
  HTMLScriptElement__.prototype.constructor = HTMLScriptElement__;

  function createElement__(tagName) {
    tagName = String(tagName || "").toLowerCase();
    var el;
    if (tagName === "div") el = new HTMLDivElement__();
    else if (tagName === "iframe") el = new HTMLIFrameElement__();
    else if (tagName === "script") el = new HTMLScriptElement__();
    else el = new Element__(tagName);
    Element__.call(el, tagName);
    return el;
  }

  var voidTags__ = {
    area: 1, base: 1, br: 1, col: 1, embed: 1, hr: 1, img: 1,
    input: 1, link: 1, meta: 1, param: 1, source: 1, track: 1, wbr: 1,
  };
  function parseHTML__(html, parent) {
    var stack = [{
      tagName: "#fragment",
      children: parent.children,
      appendChild: function (child) { parent.appendChild(child); },
    }];
    var pendingText = "";
    function flushText__() {
      if (pendingText) {
        stack[stack.length - 1].children.push(pendingText);
        pendingText = "";
      }
    }
    var i = 0;
    while (i < html.length) {
      var lt = html.indexOf("<", i);
      if (lt < 0) { pendingText += html.slice(i); break; }
      if (lt > i) pendingText += html.slice(i, lt);
      var gt = html.indexOf(">", lt + 1);
      if (gt < 0) break;
      var raw = html.slice(lt + 1, gt).trim();
      var closing = raw.charAt(0) === "/";
      var selfClose = raw.charAt(raw.length - 1) === "/";
      var body = (closing ? raw.slice(1) : raw).replace(/\/$/, "").trim();
      var name = body.split(/[\s]+/)[0].toLowerCase();
      if (!name) { i = gt + 1; continue; }
      if (closing) {
        for (var k = stack.length - 1; k > 0; k--) {
          if (stack[k].tagName && stack[k].tagName.toLowerCase() === name) {
            stack.length = k;
            break;
          }
        }
      } else {
        flushText__();
        var el = createElement__(name);
        var rest = body.slice(body.indexOf(name) + name.length);
        var attrRe = /([^\s"'>\/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>]+)))?/g;
        var am;
        while ((am = attrRe.exec(rest))) {
          var attrName = am[1].toLowerCase();
          var attrValue = am[2] !== undefined ? am[2] : (am[3] !== undefined ? am[3] : (am[4] !== undefined ? am[4] : ""));
          el.setAttribute(attrName, attrValue);
        }
        stack[stack.length - 1].appendChild(el);
        if (!selfClose && !voidTags__[name]) stack.push(el);
      }
      i = gt + 1;
    }
    flushText__();
  }
  function serializeNode__(node) {
    if (typeof node === "string") return node;
    var tag = node.tagName.toLowerCase();
    var out = "<" + tag;
    for (var k in node.attributes) {
      if (Object.prototype.hasOwnProperty.call(node.attributes, k)) {
        out += " " + k + '="' + String(node.attributes[k]).replace(/"/g, "&quot;") + '"';
      }
    }
    out += ">";
    if (voidTags__[tag]) return out;
    if (node.children) {
      for (var i = 0; i < node.children.length; i++) out += serializeNode__(node.children[i]);
    }
    return out + "</" + tag + ">";
  }
  Object.defineProperty(Element__.prototype, "innerHTML", {
    configurable: true,
    get: function () {
      var out = "";
      for (var i = 0; i < this.children.length; i++) out += serializeNode__(this.children[i]);
      return out;
    },
    set: function (value) {
      this.children = [];
      parseHTML__(String(value == null ? "" : value), this);
    },
  });

  var docLocation__ = {
    href: "https://duck.ai/",
    origin: __goOrigin,
    protocol: "https:",
    host: "duck.ai",
    hostname: "duck.ai",
    port: "",
    pathname: "/",
    search: "",
    hash: "",
  };

  function makeDocument__() {
    var docEl = new Element__("html");
    var head = new Element__("head");
    var body = new Element__("body");
    docEl.ownerDocument = docEl;
    head.ownerDocument = head;
    body.ownerDocument = body;
    docEl.appendChild(head);
    docEl.appendChild(body);

    var doc = {
      documentElement: docEl,
      head: head,
      body: body,
      cookie: "",
      title: "",
      referrer: "",
      URL: "https://duck.ai/",
      domain: "duck.ai",
      readyState: "complete",
      visibilityState: "visible",
      hidden: false,
      defaultView: null,
      __jsa__: null,
      location: docLocation__,
      createElement: function (tagName) { var el = createElement__(tagName); el.ownerDocument = this; return el; },
      createTextNode: function () { return {}; },
      createComment: function () { return {}; },
      createEvent: function () { return { initEvent: function () {} }; },
      dispatchEvent: function () { return true; },
      addEventListener: function () {},
      removeEventListener: function () {},
      querySelectorAll: function (selector) { return docEl.querySelectorAll(selector); },
      querySelector: function (selector) {
        return selector === "#jsa" && this.__jsa__ ? this.__jsa__ : docEl.querySelector(selector);
      },
      getElementById: function (id) {
        return id === "jsa" && this.__jsa__ ? this.__jsa__ : null;
      },
    };
    docEl.ownerDocument = doc;
    head.ownerDocument = doc;
    body.ownerDocument = doc;
    return doc;
  }

  var doc__ = makeDocument__();
  var contentDoc__ = makeDocument__();
  var cspMeta__ = contentDoc__.createElement("meta");
  cspMeta__.setAttribute("http-equiv", "Content-Security-Policy");
  cspMeta__.setAttribute("content", "default-src 'none'; script-src 'unsafe-inline';");
  contentDoc__.head.appendChild(cspMeta__);

  var jsaFrame__ = doc__.createElement("iframe");
  jsaFrame__.setAttribute("id", "jsa");
  jsaFrame__.setAttribute("sandbox", "allow-scripts allow-same-origin");
  jsaFrame__.style.cssText = "position: absolute; left: -9999px; top: -9999px;";
  jsaFrame__.srcdoc = "<!DOCTYPE html>\n<html>\n<head>\n<meta http-equiv=\"Content-Security-Policy\" content=\"default-src 'none'; script-src 'unsafe-inline';\">\n</head>\n<body></body>\n</html>";

  var screenObj__ = {
    width: scrW__,
    height: scrH__,
    availWidth: availW__,
    availHeight: availH__,
    colorDepth: 24,
    pixelDepth: 24,
  };

  var contentWin__ = {
    Array: Array, Promise: Promise, Proxy: Proxy, Symbol: Symbol,
    Object: Object, JSON: JSON, Math: Math, Date: Date,
    String: String, Number: Number, Boolean: Boolean, RegExp: RegExp,
    Map: Map, Set: Set, WeakMap: WeakMap, WeakSet: WeakSet,
    Error: Error, TypeError: TypeError, RangeError: RangeError,
    ReferenceError: ReferenceError, SyntaxError: SyntaxError,
    EvalError: EvalError, URIError: URIError,
    Uint8Array: Uint8Array, Uint16Array: Uint16Array, Uint32Array: Uint32Array,
    Int8Array: Int8Array, Int16Array: Int16Array, Int32Array: Int32Array,
    Float32Array: Float32Array, Float64Array: Float64Array,
    ArrayBuffer: ArrayBuffer, DataView: DataView,
    TextEncoder: TextEncoder__,
    navigator: navigator__,
    document: contentDoc__,
    location: { href: "about:srcdoc", origin: "null", protocol: "about:", host: "", hostname: "", port: "", pathname: "srcdoc", search: "", hash: "" },
    btoa: function (v) { return __goBtoa(v); },
    atob: function (v) { return __goAtob(v); },
    setTimeout: function (fn) { if (typeof fn === "function") fn(); return 0; },
    clearTimeout: function () {},
    setInterval: function () { return 0; },
    clearInterval: function () {},
    addEventListener: function () {},
    removeEventListener: function () {},
    postMessage: function () {},
    getComputedStyle: function (el) { return el && el.style ? el.style : { getPropertyValue: function () { return ""; }, cssText: "" }; },
    screen: screenObj__,
    crypto: { subtle: { digest: function () { return Promise.resolve(new ArrayBuffer(32)); } } },
    performance: { now: function () { return Date.now() - pageStart__ + Math.random(); } },
    console: { log: function () {}, warn: function () {}, error: function () {}, info: function () {}, debug: function () {} },
    __jsaCallbacks__: {},
    constructor: function Window() {},
  };
  contentWin__.self = contentWin__;
  contentWin__.window = contentWin__;
  contentWin__.top = globalThis;
  contentWin__.parent = globalThis;
  contentWin__[Symbol.toStringTag] = "Window";
  contentWin__.Window = function Window() {};
  contentWin__.Window.prototype = contentWin__;
  contentDoc__.defaultView = contentWin__;
  jsaFrame__.contentDocument = contentDoc__;
  jsaFrame__.contentWindow = contentWin__;

  doc__.body.appendChild(jsaFrame__);
  doc__.__jsa__ = jsaFrame__;

  function defProp__(obj, name, value) {
    Object.defineProperty(obj, name, { value: value, writable: true, configurable: true });
  }
  defProp__(globalThis, "window", globalThis);
  defProp__(globalThis, "self", globalThis);
  defProp__(globalThis, "top", globalThis);
  defProp__(globalThis, "document", doc__);
  defProp__(globalThis, "location", docLocation__);
  defProp__(globalThis, "navigator", navigator__);
  defProp__(globalThis, "TextEncoder", TextEncoder__);
  defProp__(globalThis, "Element", Element__);
  defProp__(globalThis, "HTMLElement", HTMLElement__);
  defProp__(globalThis, "HTMLDivElement", HTMLDivElement__);
  defProp__(globalThis, "HTMLIFrameElement", HTMLIFrameElement__);
  defProp__(globalThis, "HTMLScriptElement", HTMLScriptElement__);
  defProp__(globalThis, "NodeList", NodeList__);
  defProp__(globalThis, "__DDG_BE_VERSION__", "dev");
  defProp__(globalThis, "__DDG_FE_CHAT_HASH__", "hash");
  defProp__(globalThis, "Window", function Window() {});
  try { defProp__(globalThis.Window, "prototype", globalThis); } catch (e) {}
  if (typeof Symbol !== "undefined" && Symbol.toStringTag) {
    defProp__(globalThis, Symbol.toStringTag, "Window");
    defProp__(contentWin__, Symbol.toStringTag, "Window");
  }
  defProp__(globalThis, "btoa", function (v) { return __goBtoa(v); });
  defProp__(globalThis, "atob", function (v) { return __goAtob(v); });
  defProp__(globalThis, "getComputedStyle", function (el) {
    return el && el.style ? el.style : { getPropertyValue: function () { return ""; }, cssText: "" };
  });
  defProp__(globalThis, "setTimeout", function (fn) { if (typeof fn === "function") fn(); return 0; });
  defProp__(globalThis, "clearTimeout", function () {});
  defProp__(globalThis, "setInterval", function () { return 0; });
  defProp__(globalThis, "clearInterval", function () {});
  defProp__(globalThis, "performance", {
    now: function () { return Date.now() - pageStart__ + Math.random(); },
    timing: { navigationStart: pageStart__ },
    memory: { jsHeapSizeLimit: 2172649472, totalJSHeapSize: 10000000, usedJSHeapSize: 8000000 },
    timeOrigin: pageStart__,
  });
  defProp__(globalThis, "crypto", {
    subtle: { digest: function () { return Promise.resolve(new ArrayBuffer(32)); } },
    getRandomValues: function (arr) {
      for (var i = 0; i < arr.length; i++) arr[i] = Math.floor(Math.random() * 256);
      return arr;
    },
  });
  defProp__(globalThis, "screen", screenObj__);
  defProp__(globalThis, "history", { length: 1, state: null, scrollRestoration: "auto" });
  defProp__(globalThis, "localStorage", (function () {
    var s = {};
    return {
      getItem: function (k) { return s[k] !== undefined ? s[k] : null; },
      setItem: function (k, v) { s[String(k)] = String(v); },
      removeItem: function (k) { delete s[String(k)]; },
      clear: function () { s = {}; },
      get length() { return Object.keys(s).length; },
      key: function (i) { return Object.keys(s)[i] || null; },
    };
  })());
  defProp__(globalThis, "sessionStorage", (function () {
    var s = {};
    return {
      getItem: function (k) { return s[k] !== undefined ? s[k] : null; },
      setItem: function (k, v) { s[String(k)] = String(v); },
      removeItem: function (k) { delete s[String(k)]; },
      clear: function () { s = {}; },
      get length() { return Object.keys(s).length; },
      key: function (i) { return Object.keys(s)[i] || null; },
    };
  })());
  defProp__(globalThis, "console", {
    log: function () {}, warn: function () {}, error: function () {}, info: function () {}, debug: function () {},
  });
  defProp__(globalThis, "XMLHttpRequest", function () {
    this.open = function () {}; this.send = function () {}; this.setRequestHeader = function () {};
    this.abort = function () {}; this.readyState = 4; this.status = 200; this.responseText = "";
  });
  defProp__(globalThis, "fetch", function () { return Promise.resolve({ ok: true, status: 200, json: function () { return Promise.resolve({}); }, headers: { get: function () { return null; } } }); });
  defProp__(globalThis, "URL", function (url) {
    var u = { href: url, protocol: "https:", host: "", hostname: "", port: "", pathname: "/", search: "", hash: "", origin: __goOrigin };
    return u;
  });
  defProp__(globalThis, "URLSearchParams", function () { this.get = function () { return null; }; this.set = function () {}; this.keys = function () { return []; }; });
  defProp__(globalThis, "requestAnimationFrame", function (fn) { if (typeof fn === "function") fn(0); return 0; });
  defProp__(globalThis, "cancelAnimationFrame", function () {});
  defProp__(globalThis, "matchMedia", function () { return { matches: false, addListener: function () {}, removeListener: function () {}, addEventListener: function () {}, removeEventListener: function () {} }; });
  defProp__(globalThis, "ResizeObserver", function () { this.observe = function () {}; this.disconnect = function () {}; this.unobserve = function () {}; });
  defProp__(globalThis, "IntersectionObserver", function () { this.observe = function () {}; this.disconnect = function () {}; this.unobserve = function () {}; });
  defProp__(globalThis, "MutationObserver", function () { this.observe = function () {}; this.disconnect = function () {}; this.takeRecords = function () { return []; }; });
  defProp__(globalThis, "Image", function () {
    var img = { width: 0, height: 0, src: "", onload: null, onerror: null, naturalWidth: 0, naturalHeight: 0, complete: false };
    return img;
  });

  try { Object.defineProperty(NodeList, "name", { value: "NodeList", configurable: true }); } catch (e) {}
  try { Object.defineProperty(Element, "name", { value: "Element", configurable: true }); } catch (e) {}
  try { Object.defineProperty(HTMLElement, "name", { value: "HTMLElement", configurable: true }); } catch (e) {}
  try { Object.defineProperty(HTMLDivElement, "name", { value: "HTMLDivElement", configurable: true }); } catch (e) {}
  try { Object.defineProperty(HTMLIFrameElement, "name", { value: "HTMLIFrameElement", configurable: true }); } catch (e) {}
  try { Object.defineProperty(HTMLScriptElement, "name", { value: "HTMLScriptElement", configurable: true }); } catch (e) {}
})();
`
