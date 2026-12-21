<?php

/*
 * Builds machine/dist/waakr-machine.phar and its checksum:
 *
 *   php -d phar.readonly=0 machine/build.php
 *
 * The phar holds the machine agent and the one class it shares with the
 * Laravel agent (Host), with an autoloader of its own: no Composer, no
 * vendor directory, nothing else to install.
 */

$root = dirname(__DIR__);
$dist = __DIR__.'/dist';
$target = "{$dist}/waakr-machine.phar";

if (ini_get('phar.readonly')) {
    fwrite(STDERR, "Run with: php -d phar.readonly=0 machine/build.php\n");
    exit(1);
}

@mkdir($dist, 0755, true);
@unlink($target);

$files = ['bin/waakr-machine' => __DIR__.'/bin/waakr-machine', 'src/Host.php' => "{$root}/src/Host.php"];

foreach (glob(__DIR__.'/src/*.php') ?: [] as $file) {
    $files['machine/'.basename($file)] = $file;
}

ksort($files);

$phar = new Phar($target, 0, 'waakr-machine.phar');
$phar->startBuffering();

foreach ($files as $name => $file) {
    $contents = (string) file_get_contents($file);

    /* The shebang of the script would be printed: the stub has its own. */
    $phar->addFromString($name, $name === 'bin/waakr-machine' ? (preg_replace('/^#!.*\n/', '', $contents) ?? $contents) : $contents);
}

$phar->setStub(<<<'STUB'
#!/usr/bin/env php
<?php
Phar::mapPhar('waakr-machine.phar');
spl_autoload_register(function (string $class): void {
    $map = [
        'KobaltDigital\\Waakr\\Machine\\' => 'phar://waakr-machine.phar/machine/',
        'KobaltDigital\\Waakr\\' => 'phar://waakr-machine.phar/src/',
    ];
    foreach ($map as $prefix => $directory) {
        if (str_starts_with($class, $prefix)) {
            $file = $directory.str_replace('\\', '/', substr($class, strlen($prefix))).'.php';
            if (is_file($file)) {
                require $file;
            }
            return;
        }
    }
});
require 'phar://waakr-machine.phar/bin/waakr-machine';
__HALT_COMPILER();
STUB);

$phar->stopBuffering();
unset($phar);

chmod($target, 0755);
file_put_contents("{$target}.sha256", hash_file('sha256', $target)."  waakr-machine.phar\n");

echo 'Built ', $target, ' (', count($files), " files)\n";
