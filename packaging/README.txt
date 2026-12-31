filebridge @VERSION@ for @SYSTEM@

A client for remote storage: SFTP, FTP, SMB, WebDAV, S3 and online services.
All about it: @PAGE@
The licences of what is in it: LICENCES.txt
@UNSIGNED@
BEGIN
@BEGIN@

UPDATE
  An engine that runs goes on with the old version, until it is stopped. Close
  what programs have open in folders of filebridge first.
    filebridge engine stop
  Put the new program in the place of the old one, and then:
    filebridge engine start
  Transfers go on where they were.

REMOVE
  While the program is still there:
    filebridge unsent                   what was not sent to a server yet
    filebridge engine at-sign-in off
    filebridge engine stop
  Then delete the files that you have put into their places. Your connections,
  what was not sent yet and the key stay on this computer:
@STAYS@
