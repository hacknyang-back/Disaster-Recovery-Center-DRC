// Build only the C7 appliance. No configuration, key, source tree or repository enters this image.
const fs=require('node:fs');
const files=['init','receiver','kopia'];
const chunks=[];
let ino=0;
for(const name of files.concat("TRAILER!!!")){
 const data=files.includes(name)?fs.readFileSync(name):Buffer.alloc(0);
 const h="070701"+[++ino,0o100755,0,0,1,0,data.length,0,0,0,0,name.length+1,0].map(x=>x.toString(16).padStart(8,"0")).join("");
 const header=Buffer.from(h+name+"\0");
 for(const b of [header,data])chunks.push(b,Buffer.alloc((-b.length)&3));
}
fs.writeFileSync("ram.cpio",Buffer.concat(chunks));
