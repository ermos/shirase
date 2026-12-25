self.addEventListener('push', (event) => {
  const { title, body, url } = event.data.json()
  event.waitUntil(self.registration.showNotification(title, { body, data: url }))
})

self.addEventListener('notificationclick', (event) => {
  event.notification.close()
  if (event.notification.data) event.waitUntil(clients.openWindow(event.notification.data))
})
