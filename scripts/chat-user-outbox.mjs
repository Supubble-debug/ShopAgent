import {createHash, randomUUID} from 'node:crypto';
import {mkdirSync, readFileSync, writeFileSync, openSync, closeSync, fsyncSync, renameSync, unlinkSync, rmdirSync} from 'node:fs';
import {join} from 'node:path';

// One durable logical message, independent of network attempts. Never stores a
// token/password. A corrupt state or another active client fails closed.
export class MessageOutbox {
  constructor(directory, api, account) {
    const url = new URL(api);
    if (url.hostname === 'localhost') url.hostname = '127.0.0.1';
    this.api = url.toString().replace(/\/$/, '');
    this.account = account;
    mkdirSync(directory, {recursive: true, mode: 0o700});
    const key = createHash('sha256').update(this.api + '\0' + account).digest('hex');
    this.file = join(directory, key + '.json');
    this.lock = this.file + '.lock';
    this.owned = false;
    this.state = {version: 1, api: this.api, account, session_id: '', pending: null, last: null};
    try {
      for (let attempt = 0; attempt < 2; attempt++) {
        try {const fd = openSync(this.lock, 'wx', 0o600); writeFileSync(fd, String(process.pid));closeSync(fd);this.owned = true;break;}
        catch (error) {
          if (error.code !== 'EEXIST') throw error;
          const recovery = this.lock + '.recovery';
          try {mkdirSync(recovery, {mode: 0o700});}
          catch {throw new Error('另一个进程正在恢复消息锁；请稍后重试，不重置消息队列。');}
          try {
            // Serialize stale-lock recovery and re-read after taking the guard.
            // Another starter may already have replaced the dead owner's lock.
            let pid;
            try {pid = Number(readFileSync(this.lock, 'utf8'));}
            catch (e) {if (e.code === 'ENOENT') continue;throw e;}
            if (!Number.isSafeInteger(pid) || pid <= 0) throw new Error('消息锁文件损坏；停止发送，不能重置身份。');
            try {process.kill(pid, 0);throw new Error('同一账号已有终端在使用消息队列，请先退出另一个终端。');}
            catch (locked) {if (locked.code !== 'ESRCH') throw locked;}
            unlinkSync(this.lock);
          } finally {rmdirSync(recovery);}

        }
      }
      if (!this.owned) throw new Error('无法取得消息队列锁。');
      try {this.state = JSON.parse(readFileSync(this.file, 'utf8'));}
      catch (error) {if (error.code !== 'ENOENT') throw new Error('消息队列损坏，已停止发送；请保留文件以恢复原消息编号。');}
      if (this.state.version !== 1 || this.state.api !== this.api || this.state.account !== account || typeof this.state.session_id !== 'string' || !Object.hasOwn(this.state, 'pending') || !Object.hasOwn(this.state, 'last')) throw new Error('消息队列身份或版本不匹配，已停止发送。');
      if ([this.state.pending, this.state.last].some(value => value !== null && (typeof value !== 'object' || Array.isArray(value)))) throw new Error('消息队列记录损坏，已停止发送。');
      for (const record of [this.state.pending, this.state.last]) if (record && (typeof record.client_message_id !== 'string' || !record.client_message_id || record.client_message_id.length > 128 || typeof record.session_id !== 'string' || !record.session_id || typeof record.content !== 'string' || !Array.isArray(record.attachments) || typeof record.run_id !== 'string')) throw new Error('消息队列记录不完整，已停止发送。');
    } catch (error) {this.close();throw error;}
  }
  save() {
    const tmp = this.file + '.' + randomUUID() + '.tmp';
    const fd = openSync(tmp, 'wx', 0o600);
    try {writeFileSync(fd, JSON.stringify(this.state) + '\n');fsyncSync(fd);}
    finally {closeSync(fd);}
    renameSync(tmp, this.file);
  }
  session(id) {if (this.state.pending && this.state.pending.session_id !== id) throw new Error('待确认消息不能切换会话，请先 /retry。');this.state.session_id = id;this.save();}
  begin(content) {
    if (this.state.pending) throw new Error('上一条消息尚未确认；输入 /retry 使用原编号恢复。请勿把网络重试当成新消息。');
    if (!this.state.session_id) throw new Error('必须先保存服务器会话。');
    this.state.pending = {client_message_id: 'terminal_' + randomUUID(), session_id: this.state.session_id, content, attachments: [], run_id: ''};
    this.save(); // Must precede the first POST, including crash-before-response.
    return this.state.pending;
  }
  retry() {
    const record = this.state.pending ?? this.state.last;
    if (!record) throw new Error('没有可恢复的消息。');
    this.state.pending = record;
    this.state.session_id = record.session_id;
    this.save();
    return record;
  }
  run(id) {
    if (!this.state.pending || this.state.pending.run_id === id) return;
    if (this.state.pending.run_id) throw new Error('同一消息返回了不同 Run，已停止；请保留消息队列检查，不能换编号重试。');
    this.state.pending.run_id = id;this.save();
  }
  checkpoint(event) {
    const record = this.state.pending;
    if (!record) return;
    record.events = event.type === 'snapshot' ? [event] : [...(record.events ?? []), event];
    if (event.seq !== undefined) record.last_seq = event.seq;
    this.save();
  }
  cancel() { if (this.state.pending) { this.state.pending.canceled = true; this.save(); } }
  finish(status) {
    if (!['completed', 'failed', 'canceled'].includes(status)) return false;
    this.state.last = this.state.pending;
    this.state.pending = null;
    this.save();
    return true;
  }
  newSession() {if (this.state.pending) throw new Error('上一条消息尚未确认，请先 /retry；不能换会话绕过重试。');this.session('');}
  close() {if (this.owned) {this.owned = false;unlinkSync(this.lock);}}
}
