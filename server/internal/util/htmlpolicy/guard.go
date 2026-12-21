// Package htmlpolicy — 灵阅安全 HTML Profile v1 的唯一规范化入口。
//
// 输出 canonical HTML 后才能入库（service.ArtifactRepo 的写接口只接受 CanonicalHTML）。
// 安全边界在运行时沙箱（CSP + sandbox + 内容域隔离）；静态清洗负责规范化与数据卫生。
// 设计见 docs/design/desktop-import/design.md §四。
package htmlpolicy

// PolicyVersion — 产物页面策略版本。0 = 老产物（禁 JS），1 = Profile v1（允许受沙箱约束的内联 JS）。
type PolicyVersion int

const (
	PolicyV0 PolicyVersion = 0
	PolicyV1 PolicyVersion = 1
)

// CSPV1 — Profile v1 的 CSP（canonical meta 与内容端点响应头共用）。不含 sandbox/frame-ancestors（meta 写不进去）。
const CSPV1 = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob: image:; font-src data:; media-src data: blob:; connect-src 'none'; frame-src 'none'; child-src 'none'; worker-src 'none'; manifest-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'"

// CSPStatic — 无脚本静态变体（下载 / PDF / inline=1 / static=1 / 老客户端）的 CSP。
const CSPStatic = "default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; img-src data: blob: image:; font-src data:; media-src data: blob:; connect-src 'none'; frame-src 'none'; child-src 'none'; worker-src 'none'; manifest-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'"

// PermissionsPolicy — 内容端点响应头的权限禁单（设计 §4.2 全指令）。
const PermissionsPolicy = "accelerometer=(), autoplay=(), camera=(), clipboard-read=(), clipboard-write=(), display-capture=(), encrypted-media=(), fullscreen=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), midi=(), payment=(), picture-in-picture=(), publickey-credentials-get=(), screen-wake-lock=(), serial=(), usb=(), xr-spatial-tracking=()"

// BaselineStyleID — canonical head 里的基线占位 style id；渲染期把当前基线 CSS 填进去（基线不进库）。
const BaselineStyleID = "xh-baseline"

// GuardMarkerAttr — 注入守卫脚本的标记属性；重复 normalize 时据此丢弃旧守卫再重建（保证 fixed point）。
const GuardMarkerAttr = "data-xh-policy-guard"

// GuardScript — 内存 storage shim + Navigation API 导航守卫 + 文件选择拦截 + WebRTC/WebTransport 禁用。
// best-effort 缓解（不是安全边界）；必须排在用户脚本之前。字符串在测试里被钉住，改它要同步测试。
const guardScript = `(function(){
function makeStorage(){
var mem=Object.create(null);
return {
getItem:function(k){k=String(k);return Object.prototype.hasOwnProperty.call(mem,k)?mem[k]:null;},
setItem:function(k,v){mem[String(k)]=String(v);},
removeItem:function(k){delete mem[String(k)];},
clear:function(){mem=Object.create(null);},
key:function(i){var ks=Object.keys(mem);return i>=0&&i<ks.length?ks[i]:null;},
get length(){return Object.keys(mem).length;}
};
}
var localStore=makeStorage();
var sessionStore=makeStorage();
try{Object.defineProperty(window,'localStorage',{configurable:false,get:function(){return localStore;}});}catch(e){}
try{Object.defineProperty(window,'sessionStorage',{configurable:false,get:function(){return sessionStore;}});}catch(e){}
try{if(window.navigation&&window.navigation.addEventListener){window.navigation.addEventListener('navigate',function(e){try{if(e.cancelable){e.preventDefault();}}catch(x){}});}}catch(e){}
try{if(window.navigation){try{Object.defineProperty(window.navigation,'navigate',{value:function(){return Promise.reject(new Error('blocked'));},configurable:false});}catch(e){}}}catch(e){}
try{
var stop=function(e){var t=e.target;if(t&&t.tagName==='INPUT'&&String(t.type).toLowerCase()==='file'){e.preventDefault();e.stopImmediatePropagation();}};
document.addEventListener('click',stop,true);
document.addEventListener('change',stop,true);
if(window.HTMLInputElement&&HTMLInputElement.prototype){
try{Object.defineProperty(HTMLInputElement.prototype,'showPicker',{value:function(){throw new Error('blocked');},configurable:false});}catch(e){}
try{var d=Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'type');if(d&&d.set){Object.defineProperty(HTMLInputElement.prototype,'type',{configurable:false,get:d.get,set:function(v){if(String(v).toLowerCase()==='file'){throw new Error('blocked');}d.set.call(this,v);}});}}catch(e){}
}
}catch(e){}
try{['RTCPeerConnection','webkitRTCPeerConnection','WebTransport'].forEach(function(n){try{if(window[n]){Object.defineProperty(window,n,{value:undefined,configurable:false,writable:false});}}catch(e){}});}catch(e){}
try{document.cookie='';}catch(e){}
})();`
