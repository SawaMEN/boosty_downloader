import {build} from 'esbuild';
import {readFile, writeFile} from 'node:fs/promises';
import {createRequire} from 'node:module';
import {join} from 'node:path';
import {gzipSync} from 'node:zlib';

const require = createRequire(import.meta.url);
const {outputFiles} = await build({
  entryPoints: ['orbita.js'],
  outfile: 'orbita-player.js',
  platform: 'browser',
  format: 'iife',
  target: ['chrome100', 'firefox100', 'safari16'],
  minify: true,
  bundle: true,
  write: false
});

for (const file of outputFiles) {
  if (file.path.endsWith('.css')) {
    await writeFile('../ui/orbita-player.css', file.contents);
    continue;
  }
  // Ship the same bundle for browser playback and Subresource Integrity
  // on archived pages. Go embeds the compressed artifact.
  const bundledLicenses = [
    ['Orbita', 'LICENSE-Orbita', '.'],
    ['Vidstack', 'LICENSE', 'vidstack'],
    ['HLS.js', 'LICENSE', 'hls.js'],
    ['lit-html', 'LICENSE', 'lit-html'],
    ['media-captions', 'LICENSE', 'media-captions'],
    ['@floating-ui/dom', 'LICENSE', '@floating-ui/dom'],
    ['@floating-ui/core', 'LICENSE', '@floating-ui/core'],
    ['@floating-ui/utils', 'LICENSE', '@floating-ui/utils']
  ];
  const licenses = [];
  for (const [label, license, dependency] of bundledLicenses) {
    const path = dependency === '.' ? license : join('node_modules', dependency, license);
    const resolved = dependency === '.' ? path : require.resolve('./' + path);
    licenses.push(label + '\n' + (await readFile(resolved, 'utf8')).trim());
  }
  const header = Buffer.from('/*! Third-party licenses\n' + licenses.join('\n\n') + '\n*/\n');
  await writeFile('../ui/orbita-player.js.gz', gzipSync(Buffer.concat([header, file.contents]), {level: 9}));
}
