import test from 'node:test';
import assert from 'node:assert/strict';
import {RunOutputCursor} from './run-output-cursor.mjs';
import {MessageOutbox} from './chat-user-outbox.mjs';
import {mkdtempSync, rmSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';

test('ordered text/cards ignore duplicate events and stop at gaps', () => {
  const cursor = new RunOutputCursor();
  const events = [
    {seq:1,run_id:'r',type:'text_delta',delta:'前'},
    {seq:2,run_id:'r',type:'block_delta',block:{type:'product_card'}},
    {seq:3,run_id:'r',type:'text_delta',delta:'后'},
  ];
  const applied = [];
  for (const event of [...events, ...events]) if (cursor.accept(event)) applied.push(event);
  assert.deepEqual(applied, events);
  assert.throws(() => cursor.accept({seq:5,run_id:'r'}), {code:'sequence_gap'});
  assert.equal(cursor.seq,3);
  assert.throws(() => cursor.accept({seq:4,run_id:'foreign'}), /其他执行/);
  assert.equal(cursor.seq,3);
});

test('compaction snapshots allow explicit replacement and cursor jumps', () => {
  const cursor = new RunOutputCursor(2,'r');
  assert.ok(cursor.accept({type:'snapshot',run_id:'r',seq:20,snapshot:{content:'完整回答'}}));
  assert.equal(cursor.seq,20);
  assert.equal(cursor.accept({type:'text_delta',run_id:'r',seq:3}),false);
  assert.equal(cursor.accept({type:'snapshot',run_id:'r',seq:19}),false);
});

test('outbox atomically stores replay state/cursor, persists cancel and restores across processes', t => {
  const dir=mkdtempSync(join(tmpdir(),'shopagent-cursor-'));
  t.after(()=>rmSync(dir,{recursive:true,force:true}));
  let box=new MessageOutbox(dir,'http://127.0.0.1','account');box.session('session');box.begin('question');box.run('r');
  box.checkpoint({type:'text_delta',seq:1,run_id:'r',delta:'前'});
  box.cancel();box.close();
  box=new MessageOutbox(dir,'http://127.0.0.1','account');
  assert.equal(box.state.pending.last_seq,1);
  assert.equal(box.state.pending.events[0].delta,'前');
  assert.equal(box.state.pending.canceled,true);
  box.checkpoint({type:'snapshot',seq:20,run_id:'r',snapshot:{content:'完整'}});
  assert.equal(box.state.pending.events.length,1);assert.equal(box.state.pending.last_seq,20);
  box.close();
});
