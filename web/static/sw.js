/* Agora service worker: Web Push only (issue 0028, docs/notifications.md).
 * Served at /sw.js so its scope is the whole site. It has no fetch handler:
 * pages always come from the network.
 *
 * Pushes are Declarative Web Push JSON ({web_push: 8030, notification}).
 * Safari 18.4+ shows those itself; everywhere else this worker shows
 * payload.notification. A {type: "clear", tag} push closes the person's
 * notification after they came back on another device.
 */
'use strict';

self.addEventListener('install', function () { self.skipWaiting(); });
self.addEventListener('activate', function (event) { event.waitUntil(self.clients.claim()); });

// sameOrigin keeps a link inside Agora; anything else opens the home page.
function sameOrigin(u) {
  try {
    var url = new URL(u || '/', self.location.origin);
    if (url.origin === self.location.origin) { return url.href; }
  } catch (e) {}
  return self.location.origin + '/';
}

function closeTagged(tag) {
  return self.registration.getNotifications(tag ? { tag: tag } : undefined).then(function (list) {
    for (var i = 0; i < list.length; i++) { list[i].close(); }
    if (self.navigator && self.navigator.clearAppBadge) { return self.navigator.clearAppBadge()['catch'](function () {}); }
  });
}

self.addEventListener('push', function (event) {
  var data = {};
  try { data = event.data ? event.data.json() : {}; } catch (e) { data = {}; }
  if (data && data.type === 'clear') {
    event.waitUntil(closeTagged(String(data.tag || '')));
    return;
  }
  var n = (data && data.notification) || {};
  var url = sameOrigin(n.navigate || (n.data && n.data.url));
  var shown = self.registration.showNotification(String(n.title || 'Agora'), {
    body: String(n.body || ''),
    tag: String(n.tag || 'agora'),
    renotify: true,
    lang: n.lang || 'en',
    icon: '/static/app-icon-192.png',
    badge: '/static/app-icon-192.png',
    data: { url: url }
  });
  var badge = Promise.resolve();
  if (data && data.app_badge && self.navigator && self.navigator.setAppBadge) {
    badge = self.navigator.setAppBadge(data.app_badge)['catch'](function () {});
  }
  event.waitUntil(Promise.all([shown, badge]));
});

self.addEventListener('notificationclick', function (event) {
  event.notification.close();
  var url = sameOrigin(event.notification.data && event.notification.data.url);
  event.waitUntil(self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then(function (list) {
    for (var i = 0; i < list.length; i++) {
      var c = list[i];
      if (c.url.indexOf(self.location.origin + '/') !== 0 || !c.focus) { continue; }
      return c.focus().then(function (fc) {
        var tab = fc || c;
        if (tab.navigate) {
          // navigate works only for a page this worker controls; others
          // are asked to go there themselves (agora.js).
          return tab.navigate(url)['catch'](function () { tab.postMessage({ type: 'navigate', url: url }); });
        }
        tab.postMessage({ type: 'navigate', url: url });
      });
    }
    return self.clients.openWindow(url);
  }));
});
