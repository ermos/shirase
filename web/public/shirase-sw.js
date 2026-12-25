// SPDX-License-Identifier: MIT
// Copyright (c) 2026 ermos. Free to copy into any site: https://opensource.org/license/mit

self.addEventListener('push', (event) => {
  const { title, body, url } = event.data.json()
  event.waitUntil(self.registration.showNotification(title, { body, data: url }))
})

self.addEventListener('notificationclick', (event) => {
  event.notification.close()
  if (event.notification.data) event.waitUntil(clients.openWindow(event.notification.data))
})
