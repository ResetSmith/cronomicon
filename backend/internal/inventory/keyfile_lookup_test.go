package inventory

import (
	"strings"
	"testing"
)

// 2.5.8 SC-7: the names an inventory gives Ansible's key file variable, in
// INI and YAML, and no other lookup.
func TestKeyFileLookupNames(t *testing.T) {
	ini := `[web]
web01 ansible_host=10.0.0.1 ansible_ssh_private_key_file="{{ lookup('env','DEPLOY_KEY') }}" token="{{ lookup('env','API_TOKEN') }}"
[web:vars]
ansible_private_key_file='{{ lookup("ansible.builtin.env", "OTHER_KEY") }}'
`
	yaml := `all:
  vars:
    ansible_ssh_private_key_file: "{{ lookup('env', 'YAML_KEY') }}"
    region: "{{ lookup('env','REGION') }}"
`
	if got := strings.Join(KeyFileLookupNames(ini), ","); got != "DEPLOY_KEY,OTHER_KEY" {
		t.Errorf("ini: %s", got)
	}
	if got := strings.Join(KeyFileLookupNames(yaml), ","); got != "YAML_KEY" {
		t.Errorf("yaml: %s", got)
	}
}
