const assert = require('node:assert/strict');
const { test } = require('node:test');
const { decodeImage } = require('./http.cjs');

test('decodes complete image pixels and rejects damaged media', async () => {
  const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAYAAABytg0kAAAAH0lEQVR4nAASAO3/AmR4tP8AAAAAAAAAAAAAAAAAAwAm2AKSihO3vAAAAABJRU5ErkJggg==', 'base64');
  const response = bytes => new Response(bytes, { headers: { 'Content-Type': 'image/png' } });
  const decoded = await decodeImage(response(png));
  assert.deepEqual(decoded, { bytes: png, extension: 'png', width: 2, height: 2 });
  await assert.rejects(decodeImage(response(png.subarray(0, 30))), /live_image_decode_failed/);
});
