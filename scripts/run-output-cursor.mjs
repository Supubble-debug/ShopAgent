export class RunOutputCursor {
  constructor(seq = 0, runId = '') { this.seq = seq; this.runId = runId; }
  accept(event) {
    if (event.run_id && this.runId && event.run_id !== this.runId) throw new Error('回复属于其他执行，已停止接收');
    if (event.run_id) this.runId = event.run_id;
    // Compatibility with pre-sequence servers. New servers always number output.
    if (event.seq === undefined) return true;
    const seq = event.seq;
    if (!Number.isSafeInteger(seq) || seq < 0) throw new Error('回复序号无效');
    if (event.type === 'snapshot') {
      if (seq < this.seq) return false;
    } else {
      if (seq <= this.seq) return false;
      if (seq !== this.seq + 1) { const error = new Error('回复序号缺口，需补齐后再显示'); error.code = 'sequence_gap'; throw error; }
    }
    this.seq = seq;
    return true;
  }
}
