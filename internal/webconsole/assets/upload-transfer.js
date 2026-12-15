import {t} from './i18n.js';

const blockSize = 4 * 1024 * 1024;
const batchSize = 16;

// The cloud's verified blocks are the checkpoint. Re-reading a selection is
// safe even if its name, size and lastModified stayed the same after an edit.
export async function uploadManifest(api, source, challenge, signal, progress) {
  const entries = source.isDirectory ? source.items : [{file: source}];
  const items = [];
  const pending = [];
  const receipts = new Map();
  let completed = 0, reused = 0;
  for (const {path, file} of entries) {
    signal.throwIfAborted();
    if (!file) {
      items.push({Path: path, Folder: true});
      continue;
    }
    if (file.size > 2 ** 40) throw new Error(t('文件超过 1 TiB。'));
    const blocks = [];
    items.push({Path: path, Size: file.size, Blocks: blocks});
    for (let start = 0; start < file.size; start += blockSize) {
      if (!pending.length) progress(completed, reused, 'checking');
      const blob = file.slice(start, start + blockSize, 'application/octet-stream');
      const {id, proof} = await fingerprint(challenge, blob);
      signal.throwIfAborted();
      pending.push({id, proof, blob, blocks});
      if (pending.length === batchSize) await flush();
    }
  }
  if (pending.length) await flush();
  return {manifest: source.isDirectory ? {Items: items} : items[0], reused};

  async function flush() {
    let failures = 0;
    while (pending.length) {
      signal.throwIfAborted();
      try {
        await findReusable(api, challenge, pending, receipts, signal);
        while (pending.length) {
          signal.throwIfAborted();
          const block = pending[0];
          const {id, blob, blocks} = block;
          if (!receipts.has(id)) {
            block.attempted = true;
            const receipt = await sendBlock(`${api}/blocks`, blob, id, signal, n => progress(completed + n, reused));
            receipts.set(id, receipt);
          }
          // Recovering a lost response isn't a zero-byte transfer.
          if (!block.attempted) reused += blob.size;
          blocks.push(receipts.get(id));
          completed += blob.size;
          pending.shift();
          failures = 0;
          progress(completed, reused);
        }
      } catch (error) {
        signal.throwIfAborted();
        if (!(error instanceof TypeError || error.name === 'TimeoutError')) throw error;
        // A block may have reached the server even if its response was lost.
        // Recheck it before resending. Never retry the final publication here.
        if (!navigator.onLine) {
          progress(completed, reused, 'offline');
          await waitForRetry(signal);
        } else {
          if (failures === 3) throw new Error(t('传输中断，重试时将跳过已上传的内容。'));
          progress(completed, reused, 'retrying');
          await waitForRetry(signal, 1000 * 2 ** failures);
          failures++;
        }
      }
    }
  }
}

async function fingerprint(challenge, blob) {
  // The base64url challenge is ASCII. Both hashes share a single read of the file.
  const bytes = new Uint8Array(await new Blob([challenge, blob]).arrayBuffer());
  const id = await digest(bytes.subarray(challenge.length));
  const proof = await digest(bytes);
  return {id, proof};
}

async function digest(bytes) {
  const hash = await crypto.subtle.digest('SHA-256', bytes);
  return Array.from(new Uint8Array(hash), b => b.toString(16).padStart(2, '0')).join('');
}

async function findReusable(api, challenge, pending, receipts, signal) {
  const unique = new Map();
  for (const {id, proof, blob} of pending) {
    if (!receipts.has(id)) unique.set(id, {BlockId: id, Size: blob.size, Proof: proof});
  }
  if (!unique.size) return;
  const blocks = [...unique.values()];
  const response = await post(`${api}/reuse`, {Challenge: challenge, Blocks: blocks}, signal);
  if (!response.ok) throw uploadError(response.status);
  const {Receipts} = await response.json();
  if (!Array.isArray(Receipts) || Receipts.length !== blocks.length) throw new Error(t('上传失败，请重试。'));
  for (const [i, receipt] of Receipts.entries()) {
    if (receipt) receipts.set(blocks[i].BlockId, receipt);
  }
}

function waitForRetry(signal, delay) {
  return new Promise((resolve, reject) => {
    const timer = delay && setTimeout(ready, delay);
    function ready() {
      clearTimeout(timer);
      window.removeEventListener('online', ready);
      signal.removeEventListener('abort', ready);
      if (signal.aborted) reject(signal.reason);
      else resolve();
    }
    window.addEventListener('online', ready);
    signal.addEventListener('abort', ready);
  });
}

function sendBlock(url, blob, id, signal, progress) {
  return new Promise((resolve, reject) => {
    const request = new XMLHttpRequest();
    const cancel = () => request.abort();
    signal.addEventListener('abort', cancel, {once: true});
    request.open('POST', url);
    request.setRequestHeader('Filecloud-Block-Id', id);
    request.responseType = 'json';
    request.timeout = 180000;
    request.upload.onprogress = event => progress(event.loaded);
    request.onloadend = () => {
      signal.removeEventListener('abort', cancel);
      if (signal.aborted) reject(signal.reason);
      else if (request.status === 200 && request.response?.Receipt) resolve(request.response.Receipt);
      else if (!request.status || request.status === 200) reject(new TypeError('Transfer interrupted'));
      else if (request.status === 409) reject(new Error(t('内容校验失败，请重试。')));
      else reject(uploadError(request.status));
    };
    request.send(blob);
  });
}

export function post(url, data, signal) {
  const timeout = AbortSignal.timeout(180000);
  return fetch(url, {
    method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(data),
    redirect: 'error', signal: signal ? AbortSignal.any([signal, timeout]) : timeout,
  });
}

export function uploadError(status) {
  const reason = {
    400: '文件名或上传信息无效，请检查后重试。', 401: '登录已过期，请重新登录。',
    404: '找不到该资料库或目录。', 409: '文件夹内存在同名或仅大小写不同的条目。', 413: '文件或目录超出大小限制。',
    422: '内容校验失败，请重试。',
    429: '服务繁忙，请稍后重试。', 503: '服务暂不可用，请稍后重试。',
  };
  return new Error(t(reason[status] || '上传失败，请重试。'));
}
