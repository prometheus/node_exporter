//go:build linux && (amd64 || arm64)

package securityaudit

// sshParserProfile mirrors ssh_parser_profile and contains ELF virtual addresses, not runtime addresses.
type sshParserProfile struct {
	Entry, Caller, Interactive, SourceLevel, Result uint64
	Source, Reserved                                uint32
}

// sshParserProfileFor maps a validated external profile to the existing BPF map ABI.
func sshParserProfileFor(profile *sshProfile) sshParserProfile {
	offsets := profile.offsets
	if profile.key.programType == "bash" {
		return sshParserProfile{
			Entry: offsets["readCommand"], Caller: offsets["readerLoopReturn"],
			Interactive: offsets["interactiveShell"], SourceLevel: offsets["sourceLevel"],
			Result: offsets["globalCommand"], Source: 1,
		}
	}
	return sshParserProfile{
		Entry: offsets["parseEvent"], Caller: offsets["loopReturn"],
		Interactive: offsets["interactiveOption"], SourceLevel: offsets["sourceLevel"],
		Result: offsets["errFlag"], Source: 2,
	}
}
