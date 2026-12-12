---
title: My OWASP talk on Rust's adoption in the Linux kernel
date: 2026-12-11
tags: [linux, rust, coding, security]
---

<img src="./static/images/rust-talk.jpeg" alt="My talk" class="blog_img">

Back in mid September, I gave an hour long talk to my local OWASP (now called the Open Worldwide Application Security Project) chapter about why Rust was being adopted as the first major language addition to the Linux kernel since its creation. I was significantly delayed in writing a post about it because of two reasons. Firstly, I had to figure out how to add images to these posts, which was a minor challenge (posts are markdown files which are parsed into HTML trees). Secondly, I was spending most of my free time working on my relational database project, which I have just recently finished. I'll write a post on the development process for that in a bit. My intention for this post is to summarize the contents of that talk for posterity.

I gave this talk in reaction to the wave of CVEs discovered in the Linux kernel earlier this year, particularly the Copy Fail (CVE-2026-31431) exploit which was discovered in April. This exploit allowed an unprivileged user to gain root privileges through the execution of a single python script. I'll go into further details about how this exploit works later. This exploit was significant not because of what it was capable of, but instead because of its longevity. This exploit had first been introduced into the kernel in 2017, meaning it had remained undetected for nearly a decade before being discovered. It was only recently discovered because of a static code security analysis performed by AI. Its discovery, alongside the surge of other CVEs discovered (over 11,000 in 2026 at the time of writing, compared to only 5,683 in 2025), suggested a new reality for application security where exploits in open source code may be identified and exploited before even the developers themselves are aware of its presence. 

These exploits remained hidden for so long because they relied on subtle programming errors which are difficult to identify, even when reviewed by experienced systems programmers. They use errors like use after free, faulty pointer type-casting, and other logical errors to write information to privileged locations using unprivileged processes. The subset of humans who could identify them is small: it's restricted to those who can program in idiomatic C, intimately understand kernel internals, and have actively reviewed the code where the exploit is introduced. Given those restrictions, it can be easy to miss something for almost a decade.

Copy-Fail is actually a fantastic example of how difficult these exploits are to identify. As I mentioned, the exploit can be carried out using a single python script only slightly over 700 bytes large. However, this script is intentionally golfed and essentially unreadable in this form. For the purposes of the talk, I refactored the script into a more readable form. This version eliminated the payload bytes and kernel int values for formatting purposes.

```python
def send_payload(file, payload_pos, payload_bytes):
    sock = socket.socket(AF_ALG, SOCK_SEQPACKET, 0)
    sock.bind(("aead", "authencesn(hmac(sha256),cbc(aes))"))
    sock.setsockopt(SOL_ALG, ALG_SET_KEY, bytes.fromhex('0800010000000010' + '0'*64))
    sock.setsockopt(SOL_ALG, ALG_SET_AEAD_AUTHSIZE, None, 4)

    op_sock, _ = sock.accept()
    offset = payload_pos + 4
    op_sock.sendmsg(
        [b"A"*4 + payload_bytes], 
        [
            (SOL_ALG, ALG_SET_OP, NULL * 4),
            (SOL_ALG, ALG_SET_IV, b'\x10' + NULL * 19),
            (SOL_ALG, ALG_SET_AEAD_ASSOCLEN, b'\x08' + NULL * 3)
        ],
        MSG_MORE
    )

    read, write = os.pipe()
    os.splice(file, write, offset, offset_src = 0)
    os.splice(read, op_sock.fileno(), offset)

    try:
        op_sock.recv(8 + payload_pos)
    except:
        0

file = os.open("/usr/bin/su", READ_ONLY)
i = 0
while i < len (payload):
    send_payload(file, i, payload[i:i+4])
    i += 4
    
os.system("su")
```

The function ```send_payload``` does the work of the exploit, and it can be divided into three parts. The first part creates a new socket of the ```AF_ALG``` which is used for giving userspace programs access to the cryptographic functions of the kernel, allowing an unprivileged program to perform encryptions. It is bound to a specific algorithm called authencesn, which stands for Authenticated Encryption with Extended Sequence Numbers. The implementation of this algorithm is where the logic bug is found. The second part of the function sets up the message to be sent into this socket, consisting of the payload bytes and a few options, notably a defined ```ASSOCLEN``` value describing the length of the output buffer. The third part does the most important operation, setting up a splice between the algorithm socket and an arbitrary file. The ```splice()``` syscall passes pages by reference to whatever is on the output end of the splice, allowing the read end to write directly to the write end instead of copying data between userspace and kernelspace. This design is intentional: such operations are extremely costly (O(n) for copying vs O(1) for write by reference). This function is then called in a loop over the payload bytes, sending 4 payload bytes into the socket per call, with the target of the splice being the ```su``` binary, which is finally called to grant the user root access, the permissions to do so having been written directly into the binary.

The exploit relies on the authencesn algorithm's usage of an internal kernel structure called a scatterlist, defined as follows:

```c
struct scatterlist {
    unsigned long   page_link;
    unsigned int    offset;
    unsigned int    length;
    dma_addr_t      dma_address;
};
```

The struct describes a single node in a linked list, where ```page_link``` is the pointer to the next node (kinda, it does other things too). The remaining three values describe a section of physical memory, identified by the dma address of that memory, the offset from that address, and the length of bytes described. When chained together, a scatterlist can describe multiple non-contiguous sections of memory as one virtual block of memory, making it extremely useful and extremely dangerous. Importantly, scatterlists serve as the functional input into the splice(), as a scatterlist is used to represent the file as it exists in memory. This means that a scatterlist essentially serves a mutable reference to a portion of memory.

It is important to note that all AEAD algorithms uses their input scatterlist as their output scatterlist. Normally, to prevent writing data to secure locations, AEAD algorithms first write data to an output buffer before writing that data back to the scatterlist to ensure that no overflow occurs. This way, data is only ever read from the input, and it is effectively replaced when the output gets written to the list. However, this is only a convention, and the authencesn algorithm breaks this convention by using its scatterlist as a working space for authentication tags, the last bytes of the input scatterlist. Instead of being written into the buffer, these tag bytes are chained onto the end of the output scatterlist. Because these are chained and not copied, they still reference whatever pages the input scatterlist referenced. So a read-only input scatterlist has some of its nodes chained onto a writable output scatterlist, allowing whatever those nodes referenced to now be altered. 

The script sets up a read-only scatterlist for the ```su``` binary by splicing it into the algorithm socket. The output scatterlist is formed using parts of the input scatterlist. Then authencesn uses that output scatterlist to do a byte rearrangement required by HMAC (I don't know why, I'll find out later), and this is the critical mistake. The byte rearrangement writes to that output scatterlist, which contains some of the input file, specifically at the end of the buffer, where the tag should be located. If you define the authentication tag as being a few bytes shorter, then a write to that scatterlist would overwrite where the previous authentication tags were (this being the spliced file). So the script can write bytes directly into the target file. The payload then becomes simple: it's a set of assembly instructions which sets the UID of the current user to 0, which effectively gives the user root level access upon the execution of ```su```.

As you can see, this exploit is extremely complex, requiring detailed knowledge of multiple different Linux systems and coding structures. I was only able to make sense of the exploit after reading several writeups about the exploit and refactoring the script myself. This kind of bug is even more difficult to consider when you're already doing the hard work of writing performant code for the most widely used open-source operating system in the world. This is the primary reason why Rust is being adopted.

Rust was first approved for experimental usage in the Linux kernel in 2023, and was adopted as an official language a little over a year ago. It's a systems programming language, meaning it's designed to be used in programs which care about raw performance, zero overhead or runtime costs, and memory safety. It achieves this by borrowing several concepts which have appeared in modern programming languages.
