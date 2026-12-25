// SPDX-License-Identifier: MIT
// Copyright (c) 2026 ermos. Free to copy into any site: https://opensource.org/license/mit

// Call this from a click: browsers refuse to ask for permission otherwise.
export async function subscribe(publicKey) {
  if (!('PushManager' in window)) throw new Error('This browser has no push notifications.')
  if ((await Notification.requestPermission()) !== 'granted') throw new Error('Notifications are not allowed.')
  await navigator.serviceWorker.register('/shirase-sw.js')
  const { pushManager } = await navigator.serviceWorker.ready
  return pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: publicKey })
}
