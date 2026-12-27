'use strict';

const crypto = require('crypto');
const http = require('http');
const { fetchJSON, forwardPreviewHeaders } = require('../../../libs/shared');

const PORT = Number(process.env.PORT || 8080);
const APP_VERSION = process.env.APP_VERSION || 'baseline';
const API_URL = process.env.API_URL || 'http://api.staging.svc:80';

const server = http.createServer(async (req, res) => {
  if (req.url === '/healthz') {
    res.writeHead(200, { 'Content-Type': 'text/plain' });
    return res.end('ok');
  }

  let apiResult = null;
  let apiError = null;
  try {
    const r = await fetchJSON(`${API_URL}/info`, forwardPreviewHeaders(req));
    apiResult = r.data;
  } catch (err) {
    apiError = err.message;
  }

  const payload = {
    service: 'web',
    version: APP_VERSION,
    apiURL: API_URL,
    receivedHeaders: {
      baggage: req.headers['baggage'] || '',
      previewId: req.headers['x-preview-id'] || '',
      forwardedHost: req.headers['x-forwarded-host'] || '',
    },
    api: apiResult,
    apiError,
  };

  console.log(`[web:${APP_VERSION}] ${req.method} ${req.url} -> api=${API_URL}`);
  res.writeHead(200, { 'Content-Type': 'application/json' });
  res.end(JSON.stringify(payload, null, 2));
});

// A minimal WebSocket endpoint: it accepts the handshake, sends one text frame, and closes.
server.on('upgrade', (req, socket) => {
  const accept = crypto
    .createHash('sha1')
    .update(`${req.headers['sec-websocket-key']}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`)
    .digest('base64');
  socket.write(
    `HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`,
  );
  const message = Buffer.from(`websocket hello from web ${APP_VERSION}`);
  socket.end(Buffer.concat([Buffer.from([0x81, message.length]), message]));
});

server.listen(PORT, () => {
  console.log(`nx-monorepo web (${APP_VERSION}) listening on :${PORT} (API_URL=${API_URL})`);
});
