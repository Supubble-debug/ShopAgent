import test from 'node:test';
import assert from 'node:assert/strict';
import {AnswerDisplay} from './chat-answer-display.mjs';
for(const isTTY of [false,true])test(`snapshot display is explicit, tty=${isTTY}`,()=>{
 let output='';const display=new AnswerDisplay({isTTY,write(s){output+=s;}});
 for(const s of ['\n  ```\n','重复。','重复。','\n  ```\n'])display.append(s);
 const before=output;assert.equal(display.snapshot(display.text.trim()),false);assert.equal(output,before);
 assert.equal(display.snapshot('真正修正的正文'),true);
 if(isTTY)assert.match(output,/\x1b\[2J\x1b\[H/);else {assert.match(output,/此前内容仍保留/);assert.doesNotMatch(output,/替换此前内容|\x1b/);}
});
