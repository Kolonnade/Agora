/* Hands Kampanile's subscribe module to agora.js, which is a plain script and
 * can't import it: window.agoraPush, announced by an 'agora:push' event. The
 * server serves the module from the Kampanile package, with no-cache.
 */
import * as push from '/kampanile/subscribe.js';

push.listenForNavigate(); // a click on a notification asks a tab the worker doesn't control to go there
window.agoraPush = push;
document.dispatchEvent(new Event('agora:push'));
